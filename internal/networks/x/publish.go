package x

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/spacingmind/lazypost/internal/networks"
)

// publishState is the resumable state X publishing keeps between attempts.
// It only holds media ids already uploaded, so a retry never re-uploads.
type publishState struct {
	MediaIDs []string `json:"media_ids"`
}

// parsePublishState decodes req.State. Empty or null state yields nil.
func parsePublishState(raw json.RawMessage) ([]string, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var s publishState
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	return s.MediaIDs, nil
}

// stateBytes encodes uploaded media ids as resume state.
func stateBytes(ids []string) json.RawMessage {
	if len(ids) == 0 {
		return nil
	}
	b, err := json.Marshal(publishState{MediaIDs: ids})
	if err != nil {
		return nil
	}
	return b
}

// withState attaches resume state to an error when some work was done.
func withState(err error, ids []string) error {
	if len(ids) == 0 {
		return err
	}
	var ne *networks.Error
	if errors.As(err, &ne) {
		ne.State = stateBytes(ids)
	}
	return err
}

// Publish uploads any media, creates the tweet and returns its id and URL.
func (c *Client) Publish(ctx context.Context, req networks.PublishRequest) (networks.PublishResult, error) {
	var result networks.PublishResult

	access := strings.TrimSpace(req.Tokens.Access)
	if access == "" {
		return result, &networks.Error{Kind: networks.KindAuthRevoked, Msg: "X access token is missing"}
	}

	uploaded, err := parsePublishState(req.State)
	if err != nil {
		return result, &networks.Error{Kind: networks.KindPermanent, Msg: "invalid X publish state", Err: err}
	}
	// Never mutate the caller's backing array.
	mediaIDs := append([]string(nil), uploaded...)

	// Reuse ids from a previous attempt; upload only the remaining media.
	for i := len(mediaIDs); i < len(req.Media); i++ {
		id, uerr := c.uploadMedia(ctx, access, req.Media[i])
		if uerr != nil {
			return result, withState(uerr, mediaIDs)
		}
		mediaIDs = append(mediaIDs, id)
	}

	tweetID, terr := c.createTweet(ctx, access, req.Text, mediaIDs)
	if terr != nil {
		return result, withState(terr, mediaIDs)
	}

	return networks.PublishResult{
		ExternalID: tweetID,
		URL:        tweetURL(req.Channel.Handle, tweetID),
	}, nil
}

// tweetURL builds the public status URL, falling back to the i/web form when
// the channel has no handle.
func tweetURL(handle, tweetID string) string {
	h := strings.TrimPrefix(strings.TrimSpace(handle), "@")
	if h == "" {
		return "https://x.com/i/web/status/" + url.PathEscape(tweetID)
	}
	return "https://x.com/" + url.PathEscape(h) + "/status/" + url.PathEscape(tweetID)
}

type mediaUploadResponse struct {
	Data struct {
		ID            string `json:"id"`
		MediaIDString string `json:"media_id_string"`
		MediaKey      string `json:"media_key"`
	} `json:"data"`
	MediaIDString string `json:"media_id_string"`
}

// uploadMedia sends one file to POST /2/media/upload and returns its media id.
func (c *Client) uploadMedia(ctx context.Context, access string, item networks.MediaItem) (string, *networks.Error) {
	f, err := os.Open(item.LocalPath)
	if err != nil {
		return "", &networks.Error{Kind: networks.KindPermanent, Msg: "opening media file failed", Err: err}
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(f)
	if err != nil {
		return "", &networks.Error{Kind: networks.KindPermanent, Msg: "reading media file failed", Err: err}
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("media", filepath.Base(item.LocalPath))
	if err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "building media upload failed", Err: err}
	}
	if _, err := part.Write(data); err != nil {
		return "", &networks.Error{Kind: networks.KindPermanent, Msg: "reading media file failed", Err: err}
	}
	if err := mw.WriteField("media_category", "tweet_image"); err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "building media upload failed", Err: err}
	}
	if err := mw.Close(); err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "building media upload failed", Err: err}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiURL("/2/media/upload"), &body)
	if err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "building media upload request failed", Err: err}
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+access)

	status, header, respBody, nerr := c.do(req)
	if nerr != nil {
		return "", nerr
	}
	if status < 200 || status >= 300 {
		return "", c.statusError(status, header, respBody)
	}

	var mr mediaUploadResponse
	if err := decodeJSON(respBody, &mr); err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "decoding X media response failed", Err: err}
	}
	for _, id := range []string{mr.Data.ID, mr.Data.MediaIDString, mr.MediaIDString} {
		if strings.TrimSpace(id) != "" {
			return id, nil
		}
	}
	return "", &networks.Error{Kind: networks.KindTransient, Msg: "X media upload returned no media id"}
}

type tweetPayload struct {
	Text  string      `json:"text,omitempty"`
	Media *tweetMedia `json:"media,omitempty"`
}

type tweetMedia struct {
	MediaIDs []string `json:"media_ids"`
}

type tweetResponse struct {
	Data struct {
		ID string `json:"id"`
	} `json:"data"`
}

// createTweet POSTs the tweet, attaching media ids when present.
func (c *Client) createTweet(ctx context.Context, access, text string, mediaIDs []string) (string, *networks.Error) {
	payload := tweetPayload{Text: text}
	if len(mediaIDs) > 0 {
		payload.Media = &tweetMedia{MediaIDs: mediaIDs}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", &networks.Error{Kind: networks.KindPermanent, Msg: "building X tweet failed", Err: err}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiURL("/2/tweets"), bytes.NewReader(raw))
	if err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "building X tweet request failed", Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+access)

	status, header, body, nerr := c.do(req)
	if nerr != nil {
		return "", nerr
	}
	if status < 200 || status >= 300 {
		return "", c.statusError(status, header, body)
	}

	var tr tweetResponse
	if err := decodeJSON(body, &tr); err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "decoding X tweet response failed", Err: err}
	}
	if strings.TrimSpace(tr.Data.ID) == "" {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "X tweet response returned no id"}
	}
	return tr.Data.ID, nil
}
