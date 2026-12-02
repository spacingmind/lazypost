package mcp

import (
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// DTOs mirror the shapes the REST API returns so agents see one vocabulary
// across both front ends. They are duplicated rather than imported from
// internal/api on purpose: the MCP server depends only on core and domain.

func timeUTC(t time.Time) time.Time { return t.UTC() }

func timePtrUTC(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.UTC()
	return &v
}

type channelDTO struct {
	ID             int64                `json:"id"`
	Network        domain.Network       `json:"network"`
	DisplayName    string               `json:"display_name"`
	Handle         string               `json:"handle"`
	ExternalID     string               `json:"external_id"`
	AvatarURL      string               `json:"avatar_url"`
	Status         domain.ChannelStatus `json:"status"`
	Timezone       string               `json:"timezone"`
	TokenExpiresAt *time.Time           `json:"token_expires_at"`
	CreatedAt      time.Time            `json:"created_at"`
	UpdatedAt      time.Time            `json:"updated_at"`
}

func channelDTOFrom(c domain.Channel) channelDTO {
	return channelDTO{
		ID:             c.ID,
		Network:        c.Network,
		DisplayName:    c.DisplayName,
		Handle:         c.Handle,
		ExternalID:     c.ExternalID,
		AvatarURL:      c.AvatarURL,
		Status:         c.Status,
		Timezone:       c.Timezone,
		TokenExpiresAt: timePtrUTC(c.TokenExpiresAt),
		CreatedAt:      timeUTC(c.CreatedAt),
		UpdatedAt:      timeUTC(c.UpdatedAt),
	}
}

type targetDTO struct {
	ID            int64               `json:"id"`
	ChannelID     int64               `json:"channel_id"`
	Text          string              `json:"text"`
	ReplyControl  string              `json:"reply_control,omitempty"`
	Status        domain.TargetStatus `json:"status"`
	ExternalID    string              `json:"external_id"`
	ExternalURL   string              `json:"external_url"`
	Attempts      int                 `json:"attempts"`
	LastError     string              `json:"last_error"`
	PublishedAt   *time.Time          `json:"published_at"`
	NextAttemptAt *time.Time          `json:"next_attempt_at"`
}

func targetDTOFrom(t domain.Target, baseText string) targetDTO {
	return targetDTO{
		ID:            t.ID,
		ChannelID:     t.ChannelID,
		Text:          t.EffectiveText(baseText),
		ReplyControl:  t.ReplyControl,
		Status:        t.Status,
		ExternalID:    t.ExternalID,
		ExternalURL:   t.ExternalURL,
		Attempts:      t.Attempts,
		LastError:     t.LastError,
		PublishedAt:   timePtrUTC(t.PublishedAt),
		NextAttemptAt: timePtrUTC(t.NextAttemptAt),
	}
}

type mediaDTO struct {
	ID           int64     `json:"id"`
	OriginalName string    `json:"original_name"`
	Mime         string    `json:"mime"`
	Size         int64     `json:"size"`
	Width        int       `json:"width"`
	Height       int       `json:"height"`
	Checksum     string    `json:"checksum"`
	SourceURL    string    `json:"source_url"`
	CreatedAt    time.Time `json:"created_at"`
}

func mediaDTOFrom(m domain.Media) mediaDTO {
	return mediaDTO{
		ID:           m.ID,
		OriginalName: m.OriginalName,
		Mime:         m.Mime,
		Size:         m.Size,
		Width:        m.Width,
		Height:       m.Height,
		Checksum:     m.Checksum,
		SourceURL:    m.SourceURL,
		CreatedAt:    timeUTC(m.CreatedAt),
	}
}

type labelDTO struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

func labelDTOFrom(l domain.Label) labelDTO {
	return labelDTO{ID: l.ID, Name: l.Name, Color: l.Color}
}

type postDTO struct {
	ID          int64             `json:"id"`
	Status      domain.PostStatus `json:"status"`
	Text        string            `json:"text"`
	ScheduledAt *time.Time        `json:"scheduled_at"`
	Targets     []targetDTO       `json:"targets"`
	Media       []mediaDTO        `json:"media"`
	Labels      []labelDTO        `json:"labels"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
}

func postDTOFrom(p domain.Post) postDTO {
	targets := make([]targetDTO, 0, len(p.Targets))
	for _, t := range p.Targets {
		targets = append(targets, targetDTOFrom(t, p.BaseText))
	}
	media := make([]mediaDTO, 0, len(p.Media))
	for _, m := range p.Media {
		media = append(media, mediaDTOFrom(m))
	}
	labels := make([]labelDTO, 0, len(p.Labels))
	for _, l := range p.Labels {
		labels = append(labels, labelDTOFrom(l))
	}
	return postDTO{
		ID:          p.ID,
		Status:      p.Status,
		Text:        p.BaseText,
		ScheduledAt: timePtrUTC(p.ScheduledAt),
		Targets:     targets,
		Media:       media,
		Labels:      labels,
		CreatedAt:   timeUTC(p.CreatedAt),
		UpdatedAt:   timeUTC(p.UpdatedAt),
	}
}

type postsPageDTO struct {
	Posts      []postDTO `json:"posts"`
	NextCursor string    `json:"next_cursor"`
}

type queueSlotDTO struct {
	ID      int64  `json:"id,omitempty"`
	Weekday int    `json:"weekday"`
	Time    string `json:"time"`
}

func queueSlotDTOFrom(s domain.QueueSlot) queueSlotDTO {
	return queueSlotDTO{ID: s.ID, Weekday: int(s.Weekday), Time: s.TimeOfDay}
}
