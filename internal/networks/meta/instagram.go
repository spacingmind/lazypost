package meta

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/spacingmind/lazypost/internal/networks"
)

const (
	// instagramFallbackURL is returned when the permalink of a published
	// media object cannot be fetched; the publish itself already succeeded.
	instagramFallbackURL = "https://www.instagram.com/"

	// maxInstagramMedia is Instagram's carousel size limit.
	maxInstagramMedia = 10

	// mediaNotPublicMsg is the user-facing explanation when a media item has
	// no public HTTPS URL for Meta to fetch.
	mediaNotPublicMsg = "media must be publicly reachable over HTTPS (set LAZYPOST_PUBLIC_MEDIA_BASE_URL)"
)

// InstagramPublisher publishes to Instagram professional accounts through the
// content-container flow: create container(s), poll until Meta has processed
// them, publish, then fetch the permalink. It is built from a Client via
// NewInstagramPublisher and implements networks.Publisher.
type InstagramPublisher struct {
	client *Client
}

var _ networks.Publisher = (*InstagramPublisher)(nil)

// NewInstagramPublisher returns the Instagram publisher for a Client.
func NewInstagramPublisher(c *Client) *InstagramPublisher {
	return &InstagramPublisher{client: c}
}

// igState is the resumable state Instagram publishing keeps between attempts:
// child container ids, the parent container id and the published media id,
// so a retry never creates a second container or publishes twice.
type igState struct {
	Children    []string `json:"children,omitempty"`
	Container   string   `json:"container,omitempty"`
	PublishedID string   `json:"published_id,omitempty"`
}

// parseIGState decodes req.State. Empty or null state yields a zero state.
func parseIGState(raw json.RawMessage) (igState, error) {
	var st igState
	if len(bytes.TrimSpace(raw)) == 0 {
		return st, nil
	}
	err := json.Unmarshal(raw, &st)
	return st, err
}

// igStateBytes encodes resume state, or nil when nothing was done yet.
func igStateBytes(st igState) json.RawMessage {
	if st.Container == "" && st.PublishedID == "" && len(st.Children) == 0 {
		return nil
	}
	b, err := json.Marshal(st)
	if err != nil {
		return nil
	}
	return b
}

// igWithState attaches resume state to an error once any container exists.
func igWithState(err error, st igState) error {
	raw := igStateBytes(st)
	if raw == nil {
		return err
	}
	var ne *networks.Error
	if errors.As(err, &ne) {
		ne.State = raw
	}
	return err
}

// Publish creates Instagram container(s), waits for Meta to finish
// processing them, publishes and fetches the permalink. req.State resumes an
// interrupted attempt; a state that already carries a published id is
// returned as success without any API call, so a retry never publishes twice.
func (p *InstagramPublisher) Publish(ctx context.Context, req networks.PublishRequest) (networks.PublishResult, error) {
	c := p.client
	var result networks.PublishResult

	access := strings.TrimSpace(req.Tokens.Access)
	if access == "" {
		return result, &networks.Error{Kind: networks.KindAuthRevoked, Msg: "Meta access token is missing"}
	}
	igID := strings.TrimSpace(req.Channel.ExternalID)
	if igID == "" {
		return result, &networks.Error{Kind: networks.KindPermanent, Msg: "channel has no Instagram account id"}
	}
	if len(req.Media) == 0 {
		return result, &networks.Error{Kind: networks.KindPermanent, Msg: "instagram requires at least one image"}
	}
	if len(req.Media) > maxInstagramMedia {
		return result, &networks.Error{
			Kind: networks.KindPermanent,
			Msg:  fmt.Sprintf("instagram supports at most %d images", maxInstagramMedia),
		}
	}
	for _, m := range req.Media {
		if !isPublicHTTPS(m.PublicURL) {
			return result, &networks.Error{Kind: networks.KindPermanent, Msg: mediaNotPublicMsg}
		}
	}

	st, err := parseIGState(req.State)
	if err != nil {
		return result, &networks.Error{Kind: networks.KindPermanent, Msg: "invalid Instagram publish state", Err: err}
	}
	if st.PublishedID != "" {
		// A previous attempt already published; never publish twice.
		result.ExternalID = st.PublishedID
		result.URL = instagramFallbackURL
		return result, nil
	}

	if len(req.Media) == 1 {
		if st.Container == "" {
			id, nerr := c.createImageContainer(ctx, access, igID, req.Media[0].PublicURL, req.Text)
			if nerr != nil {
				return result, nerr // nothing was created yet; no state to keep
			}
			st.Container = id
		}
		if nerr := c.waitContainerFinished(ctx, access, st.Container); nerr != nil {
			return result, igWithState(nerr, st)
		}
	} else {
		// Carousel: create the remaining children, wait for all of them,
		// then the parent container.
		for i := len(st.Children); i < len(req.Media); i++ {
			id, nerr := c.createCarouselChild(ctx, access, igID, req.Media[i].PublicURL)
			if nerr != nil {
				return result, igWithState(nerr, st)
			}
			st.Children = append(st.Children, id)
		}
		for _, child := range st.Children {
			if nerr := c.waitContainerFinished(ctx, access, child); nerr != nil {
				return result, igWithState(nerr, st)
			}
		}
		if st.Container == "" {
			id, nerr := c.createCarouselContainer(ctx, access, igID, st.Children, req.Text)
			if nerr != nil {
				return result, igWithState(nerr, st)
			}
			st.Container = id
		}
		if nerr := c.waitContainerFinished(ctx, access, st.Container); nerr != nil {
			return result, igWithState(nerr, st)
		}
	}

	mediaID, nerr := c.publishContainer(ctx, access, igID, st.Container)
	if nerr != nil {
		// Keep the container id so a retry publishes instead of re-creating.
		return result, igWithState(nerr, st)
	}
	st.PublishedID = mediaID

	result.ExternalID = mediaID
	if permalink := c.containerPermalink(ctx, access, mediaID); permalink != "" {
		result.URL = permalink
	} else {
		result.URL = instagramFallbackURL
	}
	return result, nil
}

// isPublicHTTPS reports whether raw is an absolute https URL.
func isPublicHTTPS(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.Scheme == "https" && u.Host != ""
}

// createImageContainer creates a single-image container for /{ig}/media.
func (c *Client) createImageContainer(ctx context.Context, access, igID, imageURL, caption string) (string, *networks.Error) {
	form := url.Values{}
	form.Set("image_url", imageURL)
	if strings.TrimSpace(caption) != "" {
		form.Set("caption", caption)
	}
	body, nerr := c.graphPostForm(ctx, access, "/"+url.PathEscape(igID)+"/media", form)
	if nerr != nil {
		return "", nerr
	}
	return bodyID(body)
}

// createCarouselChild creates one is_carousel_item=true child container.
func (c *Client) createCarouselChild(ctx context.Context, access, igID, imageURL string) (string, *networks.Error) {
	form := url.Values{}
	form.Set("image_url", imageURL)
	form.Set("is_carousel_item", "true")
	body, nerr := c.graphPostForm(ctx, access, "/"+url.PathEscape(igID)+"/media", form)
	if nerr != nil {
		return "", nerr
	}
	return bodyID(body)
}

// createCarouselContainer creates the CAROUSEL parent container with its
// children and caption.
func (c *Client) createCarouselContainer(ctx context.Context, access, igID string, children []string, caption string) (string, *networks.Error) {
	form := url.Values{}
	form.Set("media_type", "CAROUSEL")
	form.Set("children", strings.Join(children, ","))
	if strings.TrimSpace(caption) != "" {
		form.Set("caption", caption)
	}
	body, nerr := c.graphPostForm(ctx, access, "/"+url.PathEscape(igID)+"/media", form)
	if nerr != nil {
		return "", nerr
	}
	return bodyID(body)
}

// publishContainer publishes a finished container via /{ig}/media_publish.
func (c *Client) publishContainer(ctx context.Context, access, igID, containerID string) (string, *networks.Error) {
	form := url.Values{}
	form.Set("creation_id", containerID)
	body, nerr := c.graphPostForm(ctx, access, "/"+url.PathEscape(igID)+"/media_publish", form)
	if nerr != nil {
		return "", nerr
	}
	return bodyID(body)
}

// containerStatusResponse covers the status fields of a media container.
type containerStatusResponse struct {
	StatusCode string `json:"status_code"`
	Status     string `json:"status"`
}

// waitContainerFinished polls GET /{container}?fields=status_code,status until
// Meta reports FINISHED. ERROR and EXPIRED are permanent. A poll timeout or
// canceled context is transient; the caller keeps the container id in State
// so a retry resumes instead of re-creating the container.
func (c *Client) waitContainerFinished(ctx context.Context, access, containerID string) *networks.Error {
	deadline := c.now().Add(c.pollTimeout)
	for {
		params := url.Values{}
		params.Set("fields", "status_code,status")
		body, nerr := c.graphGet(ctx, access, "/"+url.PathEscape(containerID), params)
		if nerr != nil {
			return nerr
		}
		var st containerStatusResponse
		if err := decodeJSON(body, &st); err != nil {
			return &networks.Error{
				Kind: networks.KindTransient,
				Msg:  "decoding Instagram container status failed",
				Err:  err,
			}
		}
		switch st.StatusCode {
		case "FINISHED":
			return nil
		case "ERROR", "EXPIRED":
			msg := fmt.Sprintf("instagram container processing failed (%s)", st.StatusCode)
			if st.Status != "" {
				msg = fmt.Sprintf("%s: %s", msg, st.Status)
			}
			return &networks.Error{Kind: networks.KindPermanent, Msg: msg}
		}
		if !c.now().Before(deadline) {
			return &networks.Error{
				Kind: networks.KindTransient,
				Msg:  "timed out waiting for instagram container processing",
			}
		}
		if err := c.sleep(ctx, c.pollInterval); err != nil {
			return &networks.Error{
				Kind: networks.KindTransient,
				Msg:  "waiting for instagram container was canceled",
				Err:  fmt.Errorf("waiting for instagram container: %w", err),
			}
		}
	}
}

// containerPermalink fetches the permalink of a published media object.
// Failures are ignored: the publish already succeeded.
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
