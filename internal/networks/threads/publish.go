package threads

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

const (
	// maxCarouselItems is Threads' carousel upper bound: 2-20 images. One
	// image is an IMAGE post, not a carousel. Official publishing reference,
	// checked 2026-12-02.
	maxCarouselItems = 20

	// mediaNotPublicMsg is the same user-facing explanation Instagram uses
	// when a media item has no public HTTPS URL for Meta to fetch.
	mediaNotPublicMsg = "media must be publicly reachable over HTTPS (set LAZYPOST_PUBLIC_MEDIA_BASE_URL)"
)

// replyControls are the product values accepted for reply_control. Empty
// means omit the parameter and let Threads apply its default.
var replyControls = map[string]bool{
	"everyone":            true,
	"accounts_you_follow": true,
	"mentioned_only":      true,
}

// threadState is the resumable state of a Threads publication. The JSON keys
// match Instagram's so a channel's existing publish_state keeps working.
type threadState struct {
	Children    []string `json:"children,omitempty"`
	Container   string   `json:"container,omitempty"`
	PublishedID string   `json:"published_id,omitempty"`
}

func parseState(raw json.RawMessage) (threadState, error) {
	var st threadState
	if len(bytes.TrimSpace(raw)) == 0 {
		return st, nil
	}
	err := json.Unmarshal(raw, &st)
	return st, err
}

func stateBytes(st threadState) json.RawMessage {
	if st.Container == "" && st.PublishedID == "" && len(st.Children) == 0 {
		return nil
	}
	b, err := json.Marshal(st)
	if err != nil {
		return nil
	}
	return b
}

// withState attaches resume state to an error once any container exists.
func withState(err error, st threadState) error {
	raw := stateBytes(st)
	if raw == nil {
		return err
	}
	var ne *networks.Error
	if errors.As(err, &ne) {
		ne.State = raw
	}
	return err
}

// Publish creates a Threads container, waits for it to finish, publishes it
// and fetches the permalink. req.State resumes an interrupted attempt: a
// published id returns success without any API call, existing container and
// child ids are never created again.
func (c *Client) Publish(ctx context.Context, req networks.PublishRequest) (networks.PublishResult, error) {
	var result networks.PublishResult
	access := strings.TrimSpace(req.Tokens.Access)
	if access == "" {
		return result, &networks.Error{Kind: networks.KindAuthRevoked, Msg: "Threads access token is missing"}
	}
	userID := strings.TrimSpace(req.Channel.ExternalID)
	if userID == "" {
		return result, &networks.Error{Kind: networks.KindPermanent, Msg: "channel has no Threads account id"}
	}
	text := req.Text
	if maxText := domain.Limits(domain.NetworkThreads).MaxText; domain.ThreadsTextLength(text) > maxText {
		return result, &networks.Error{
			Kind: networks.KindPermanent,
			Msg:  fmt.Sprintf("Threads text is %d characters; the limit is %d (emojis count as UTF-8 bytes)", domain.ThreadsTextLength(text), maxText),
		}
	}
	replyControl := strings.TrimSpace(req.ReplyControl)
	if replyControl != "" && !replyControls[replyControl] {
		return result, &networks.Error{
			Kind: networks.KindPermanent,
			Msg:  fmt.Sprintf("invalid reply_control %q (want everyone, accounts_you_follow or mentioned_only)", replyControl),
		}
	}
	if len(req.Media) == 0 && strings.TrimSpace(text) == "" {
		return result, &networks.Error{Kind: networks.KindPermanent, Msg: "a Threads text post needs text"}
	}
	if len(req.Media) > maxCarouselItems {
		return result, &networks.Error{
			Kind: networks.KindPermanent,
			Msg:  fmt.Sprintf("Threads carousels hold at most %d images", maxCarouselItems),
		}
	}
	for i, m := range req.Media {
		if m.Mime != "" && m.Mime != "image/jpeg" && m.Mime != "image/png" {
			return result, &networks.Error{
				Kind: networks.KindPermanent,
				Msg:  fmt.Sprintf("media[%d]: Threads accepts JPEG and PNG images only", i),
			}
		}
		if !isPublicHTTPS(m.PublicURL) {
			return result, &networks.Error{Kind: networks.KindPermanent, Msg: mediaNotPublicMsg}
		}
	}

	st, err := parseState(req.State)
	if err != nil {
		return result, &networks.Error{Kind: networks.KindPermanent, Msg: "invalid Threads publish state", Err: err}
	}
	if st.PublishedID != "" {
		// A previous attempt already published; never publish twice.
		result.ExternalID = st.PublishedID
		result.URL = fallbackURL
		return result, nil
	}

	switch len(req.Media) {
	case 0: // TEXT: no media and no public URL needed.
		if st.Container == "" {
			form := url.Values{}
			form.Set("media_type", "TEXT")
			form.Set("text", text)
			setReplyControl(form, replyControl)
			id, nerr := c.createContainer(ctx, access, userID, form)
			if nerr != nil {
				return result, nerr // nothing created yet; no state to keep
			}
			st.Container = id
		}
	case 1: // IMAGE.
		if st.Container == "" {
			form := url.Values{}
			form.Set("media_type", "IMAGE")
			form.Set("image_url", req.Media[0].PublicURL)
			if strings.TrimSpace(text) != "" {
				form.Set("text", text)
			}
			setReplyControl(form, replyControl)
			id, nerr := c.createContainer(ctx, access, userID, form)
			if nerr != nil {
				return result, nerr
			}
			st.Container = id
		}
	default: // CAROUSEL: children first, then the parent container.
		for i := len(st.Children); i < len(req.Media); i++ {
			form := url.Values{}
			form.Set("media_type", "IMAGE")
			form.Set("image_url", req.Media[i].PublicURL)
			form.Set("is_carousel_item", "true")
			id, nerr := c.createContainer(ctx, access, userID, form)
			if nerr != nil {
				return result, withState(nerr, st)
			}
			st.Children = append(st.Children, id)
		}
		for _, child := range st.Children {
			if nerr := c.waitContainerFinished(ctx, access, child); nerr != nil {
				return result, withState(nerr, st)
			}
		}
		if st.Container == "" {
			form := url.Values{}
			form.Set("media_type", "CAROUSEL")
			form.Set("children", strings.Join(st.Children, ","))
			if strings.TrimSpace(text) != "" {
				form.Set("text", text)
			}
			setReplyControl(form, replyControl)
			id, nerr := c.createContainer(ctx, access, userID, form)
			if nerr != nil {
				return result, withState(nerr, st)
			}
			st.Container = id
		}
	}

	if nerr := c.waitContainerFinished(ctx, access, st.Container); nerr != nil {
		return result, withState(nerr, st)
	}

	mediaID, nerr := c.publishContainer(ctx, access, userID, st.Container)
	if nerr != nil {
		// Keep the container id so a retry publishes instead of re-creating.
		return result, withState(nerr, st)
	}
	st.PublishedID = mediaID

	result.ExternalID = mediaID
	if permalink := c.containerPermalink(ctx, access, mediaID); permalink != "" {
		result.URL = permalink
	} else {
		result.URL = fallbackURL
	}
	return result, nil
}

// setReplyControl adds reply_control only when the caller supplied a value.
func setReplyControl(form url.Values, replyControl string) {
	if replyControl != "" {
		form.Set("reply_control", replyControl)
	}
}

// isPublicHTTPS reports whether raw is an absolute https URL.
func isPublicHTTPS(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.Scheme == "https" && u.Host != ""
}

// idResponse covers the {"id": ...} shape of container and publish replies.
type idResponse struct {
	ID string `json:"id"`
}

func bodyID(body []byte) (string, *networks.Error) {
	var r idResponse
	if err := decodeJSON(body, &r); err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "decoding Threads response failed", Err: err}
	}
	if strings.TrimSpace(r.ID) == "" {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "Threads response returned no id"}
	}
	return r.ID, nil
}

// createContainer POSTs /{user-id}/threads and returns the container id.
func (c *Client) createContainer(ctx context.Context, access, userID string, form url.Values) (string, *networks.Error) {
	body, nerr := c.graphPostForm(ctx, access, "/"+url.PathEscape(userID)+"/threads", form)
	if nerr != nil {
		return "", nerr
	}
	return bodyID(body)
}

// publishContainer publishes a finished container via /threads_publish.
func (c *Client) publishContainer(ctx context.Context, access, userID, containerID string) (string, *networks.Error) {
	form := url.Values{}
	form.Set("creation_id", containerID)
	body, nerr := c.graphPostForm(ctx, access, "/"+url.PathEscape(userID)+"/threads_publish", form)
	if nerr != nil {
		return "", nerr
	}
	return bodyID(body)
}

type containerStatus struct {
	Status       string `json:"status"`
	ErrorMessage string `json:"error_message"`
}

// waitContainerFinished polls GET /{container-id}?fields=status,error_message
// until Threads reports FINISHED. ERROR is permanent; a timeout or canceled
// context is transient and the caller keeps the container id in State so a
// retry resumes instead of re-creating it.
func (c *Client) waitContainerFinished(ctx context.Context, access, containerID string) *networks.Error {
	deadline := c.now().Add(c.pollTimeout)
	for {
		params := url.Values{}
		params.Set("fields", "status,error_message")
		body, nerr := c.graphGet(ctx, access, "/"+url.PathEscape(containerID), params)
		if nerr != nil {
			return nerr
		}
		var st containerStatus
		if err := decodeJSON(body, &st); err != nil {
			return &networks.Error{Kind: networks.KindTransient, Msg: "decoding Threads container status failed", Err: err}
		}
		switch strings.ToUpper(strings.TrimSpace(st.Status)) {
		case "FINISHED":
			return nil
		case "ERROR", "EXPIRED":
			msg := fmt.Sprintf("Threads container processing failed (%s)", st.Status)
			if st.ErrorMessage != "" {
				msg = fmt.Sprintf("%s: %s", msg, scrub(st.ErrorMessage, access))
			}
			return &networks.Error{Kind: networks.KindPermanent, Msg: msg}
		}
		if !c.now().Before(deadline) {
			return &networks.Error{Kind: networks.KindTransient, Msg: "timed out waiting for Threads container processing"}
		}
		if err := c.sleep(ctx, c.pollInterval); err != nil {
			return &networks.Error{
				Kind: networks.KindTransient, Msg: "waiting for Threads container was canceled",
				Err: fmt.Errorf("waiting for Threads container: %w", err),
			}
		}
	}
}

// containerPermalink fetches the permalink of a published post. Failures are
// ignored: the publish itself already succeeded and has a fallback URL.
func (c *Client) containerPermalink(ctx context.Context, access, mediaID string) string {
	params := url.Values{}
	params.Set("fields", "permalink")
	body, nerr := c.graphGet(ctx, access, "/"+url.PathEscape(mediaID), params)
	if nerr != nil {
		return ""
	}
	var resp struct {
		Permalink string `json:"permalink"`
	}
	if err := decodeJSON(body, &resp); err != nil {
		return ""
	}
	return strings.TrimSpace(resp.Permalink)
}
