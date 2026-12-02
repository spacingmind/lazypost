package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// Channels: the account list, the detail page (timezone + weekly queue) and
// dry-run demo channels. OAuth connect lives in oauth.go.

type weekdayRow struct {
	Key     string       // form field suffix: slot_mon .. slot_sun
	Label   string       // Monday .. Sunday
	Weekday time.Weekday // 0 = Sunday
	Times   string       // current editor value
	Current string       // stored slots, shown next to the editor
	Error   string       // validation message for this day
}

// Editor rows are Monday first, although time.Weekday numbers Sunday as 0.
var weekdayOrder = []weekdayRow{
	{Key: "mon", Label: "Monday", Weekday: time.Monday},
	{Key: "tue", Label: "Tuesday", Weekday: time.Tuesday},
	{Key: "wed", Label: "Wednesday", Weekday: time.Wednesday},
	{Key: "thu", Label: "Thursday", Weekday: time.Thursday},
	{Key: "fri", Label: "Friday", Weekday: time.Friday},
	{Key: "sat", Label: "Saturday", Weekday: time.Saturday},
	{Key: "sun", Label: "Sunday", Weekday: time.Sunday},
}

var commonTimezones = []string{
	"UTC", "Asia/Ho_Chi_Minh", "Asia/Tokyo", "Asia/Kolkata", "Europe/London",
	"Europe/Berlin", "America/New_York", "America/Chicago", "America/Los_Angeles",
	"Australia/Sydney", "Pacific/Auckland",
}

var slotFieldPattern = regexp.MustCompile(`^slots\[(\d+)\]`)

type channelCard struct {
	Channel      domain.Channel
	AvatarURL    string // only https URLs are rendered as images
	Initials     string
	NetworkLabel string
	ConnectURL   string // reconnect target for needs_reauth channels
}

type channelsData struct {
	Channels       []channelCard
	ConnectX       bool
	ConnectMeta    bool
	ConnectThreads bool
}

type channelData struct {
	Channel       domain.Channel
	AvatarURL     string
	Initials      string
	NetworkLabel  string
	Timezone      string
	TimezoneError string
	Zones         []string
	Days          []weekdayRow
	NextFreeSlot  string
	QueueError    string
}

func (s *Server) registerChannels(mux *http.ServeMux) {
	mux.HandleFunc("GET /channels", s.channelsPage)
	mux.HandleFunc("GET /channels/{id}", s.channelDetail)
	mux.HandleFunc("POST /channels/demo", s.channelDemo)
	mux.HandleFunc("POST /channels/{id}/disconnect", s.channelDisconnect)
	mux.HandleFunc("POST /channels/{id}/timezone", s.channelTimezone)
	mux.HandleFunc("POST /channels/{id}/queue", s.channelQueue)
	// Explicit GET handlers are needed because the catch-all GET "/" route
	// would otherwise answer these paths with 404 instead of 405.
	mux.HandleFunc("GET /channels/demo", postOnly)
	mux.HandleFunc("GET /channels/{id}/disconnect", postOnly)
	mux.HandleFunc("GET /channels/{id}/timezone", postOnly)
	mux.HandleFunc("GET /channels/{id}/queue", postOnly)
}

// postOnly rejects a GET on a route that changes state.
func postOnly(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", http.MethodPost)
	http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
}

func (s *Server) channelsPage(w http.ResponseWriter, r *http.Request) {
	data := channelsData{
		ConnectX:       s.Registry.Connectors[domain.NetworkX] != nil,
		ConnectMeta:    s.Registry.Connectors[domain.NetworkFacebookPage] != nil,
		ConnectThreads: s.Registry.Connectors[domain.NetworkThreads] != nil,
	}
	if s.Service != nil {
		channels, err := s.Service.ListChannels(r.Context())
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		for _, ch := range channels {
			data.Channels = append(data.Channels, channelCard{
				Channel:      ch,
				AvatarURL:    safeAvatarURL(ch.AvatarURL),
				Initials:     initials(ch.DisplayName),
				NetworkLabel: networkLabel(ch.Network),
				ConnectURL:   reconnectURL(ch.Network),
			})
		}
	}
	s.render(w, r, http.StatusOK, "channels.html", "Channels", "channels", data)
}

func (s *Server) channelDetail(w http.ResponseWriter, r *http.Request) {
	ch, ok := s.requestChannel(w, r)
	if !ok {
		return
	}
	data, err := s.channelViewStored(r.Context(), ch, ch.Timezone)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "channel.html", "Channel details", "channels", data)
}

func (s *Server) channelDemo(w http.ResponseWriter, r *http.Request) {
	if !s.Cfg.PublishDryRun {
		s.userError(w, r, http.StatusNotFound, "Demo channels are only available when LAZYPOST_PUBLISH_DRY_RUN is enabled.")
		return
	}
	network := domain.Network(r.FormValue("network"))
	name := strings.TrimSpace(r.FormValue("name"))
	if !network.Valid() || name == "" {
		s.userError(w, r, http.StatusBadRequest, "Choose a network and enter a name for the demo channel.")
		return
	}
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		s.serverError(w, r, err)
		return
	}
	tz := s.Cfg.DefaultTZ
	if tz == "" {
		tz = "UTC"
	}
	ch := domain.Channel{
		Network:     network,
		DisplayName: name,
		ExternalID:  fmt.Sprintf("demo-%s-%s", network, base64.RawURLEncoding.EncodeToString(suffix)),
		Status:      domain.ChannelConnected,
		Timezone:    tz,
		MetaJSON:    "{}",
	}
	if s.Store == nil {
		s.userError(w, r, http.StatusServiceUnavailable, "Channels are not available right now.")
		return
	}
	if _, err := s.Store.UpsertChannel(r.Context(), ch, nil, nil); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.redirectFlash(w, r, "/channels", "ok", "Added demo channel: "+name)
}

func (s *Server) channelDisconnect(w http.ResponseWriter, r *http.Request) {
	id, ok := s.requestChannelID(w, r)
	if !ok {
		return
	}
	if err := s.Service.DisconnectChannel(r.Context(), id); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			s.userError(w, r, http.StatusNotFound, "That channel no longer exists.")
			return
		}
		s.serverError(w, r, err)
		return
	}
	s.redirectFlash(w, r, "/channels", "ok", "Channel disconnected.")
}

func (s *Server) channelTimezone(w http.ResponseWriter, r *http.Request) {
	ch, ok := s.requestChannel(w, r)
	if !ok {
		return
	}
	tz := strings.TrimSpace(r.FormValue("timezone"))
	if tz == "" {
		tz = strings.TrimSpace(r.FormValue("timezone_preset"))
	}
	invalid := tz == ""
	if !invalid {
		_, err := time.LoadLocation(tz)
		invalid = err != nil
	}
	if invalid {
		data, err := s.channelViewStored(r.Context(), ch, tz)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		data.TimezoneError = fmt.Sprintf("%q is not a valid IANA timezone", tz)
		s.render(w, r, http.StatusUnprocessableEntity, "channel.html", "Channel details", "channels", data)
		return
	}
	if err := s.Service.SetChannelTimezone(r.Context(), ch.ID, tz); err != nil {
		var ve *domain.ValidationError
		if errors.As(err, &ve) {
			data, viewErr := s.channelViewStored(r.Context(), ch, tz)
			if viewErr != nil {
				s.serverError(w, r, viewErr)
				return
			}
			data.TimezoneError = ve.Fields["timezone"]
			s.render(w, r, http.StatusUnprocessableEntity, "channel.html", "Channel details", "channels", data)
			return
		}
		s.serverError(w, r, err)
		return
	}
	s.redirectFlash(w, r, fmt.Sprintf("/channels/%d", ch.ID), "ok", "Timezone updated.")
}

func (s *Server) channelQueue(w http.ResponseWriter, r *http.Request) {
	ch, ok := s.requestChannel(w, r)
	if !ok {
		return
	}
	slots, days, dayByIndex := parseQueueForm(r)
	if _, err := s.Service.SetQueue(r.Context(), ch.ID, slots); err != nil {
		var ve *domain.ValidationError
		if !errors.As(err, &ve) {
			if errors.Is(err, domain.ErrNotFound) {
				s.userError(w, r, http.StatusNotFound, "That channel no longer exists.")
			} else {
				s.serverError(w, r, err)
			}
			return
		}
		for field, msg := range ve.Fields {
			match := slotFieldPattern.FindStringSubmatch(field)
			if match != nil {
				idx, convErr := strconv.Atoi(match[1])
				if convErr == nil {
					if key, found := dayByIndex[idx]; found {
						setDayError(days, key, msg)
						continue
					}
				}
			}
		}
		data, viewErr := s.channelView(r.Context(), ch, ch.Timezone, days)
		if viewErr != nil {
			s.serverError(w, r, viewErr)
			return
		}
		for _, day := range days {
			if day.Error != "" {
				data.QueueError = "Please correct the highlighted days."
				break
			}
		}
		if data.QueueError == "" {
			for _, msg := range ve.Fields {
				data.QueueError = msg
				break
			}
		}
		s.render(w, r, http.StatusUnprocessableEntity, "channel.html", "Channel details", "channels", data)
		return
	}
	s.redirectFlash(w, r, fmt.Sprintf("/channels/%d", ch.ID), "ok", "Queue updated.")
}

// channelViewStored is channelView with the queue editor pre-filled from the
// stored slots. Every render that is not a failed queue POST must use it: an
// empty editor would wipe the whole queue the next time the user saves it.
func (s *Server) channelViewStored(ctx context.Context, ch domain.Channel, tz string) (channelData, error) {
	data, err := s.channelView(ctx, ch, tz, newWeekdayRows())
	if err != nil {
		return data, err
	}
	for i := range data.Days {
		data.Days[i].Times = data.Days[i].Current
	}
	return data, nil
}

// channelView fills the read-only parts of the detail page. The caller owns
// the editable Times/Error fields so re-rendering after a failed POST keeps
// exactly what the user typed.
func (s *Server) channelView(ctx context.Context, ch domain.Channel, tz string, days []weekdayRow) (channelData, error) {
	data := channelData{
		Channel:      ch,
		AvatarURL:    safeAvatarURL(ch.AvatarURL),
		Initials:     initials(ch.DisplayName),
		NetworkLabel: networkLabel(ch.Network),
		Timezone:     tz,
		Zones:        commonTimezones,
		Days:         days,
	}
	if s.Service == nil {
		data.NextFreeSlot = "Unavailable right now."
		return data, nil
	}
	slots, err := s.Service.GetQueue(ctx, ch.ID)
	if err != nil {
		return data, err
	}
	stored := map[string][]string{}
	for _, sl := range slots {
		key := dayKey(sl.Weekday)
		stored[key] = append(stored[key], sl.TimeOfDay)
	}
	for i := range data.Days {
		data.Days[i].Current = strings.Join(stored[data.Days[i].Key], ", ")
	}
	next, err := s.Service.NextFreeSlot(ctx, ch.ID)
	switch {
	case err == nil:
		data.NextFreeSlot = fmtTime(next, tz)
	case errors.Is(err, domain.ErrNotFound):
		data.NextFreeSlot = "Add queue slots to see the next free slot."
	default:
		s.Logger.Warn("next free slot unavailable", "channel_id", ch.ID, "error", err)
		data.NextFreeSlot = "Unavailable right now."
	}
	return data, nil
}

func parseQueueForm(r *http.Request) ([]domain.QueueSlot, []weekdayRow, map[int]string) {
	days := newWeekdayRows()
	dayByIndex := map[int]string{}
	var slots []domain.QueueSlot
	for i := range days {
		raw := r.FormValue("slot_" + days[i].Key)
		days[i].Times = raw
		for _, part := range strings.Split(raw, ",") {
			t := strings.TrimSpace(part)
			if t == "" {
				continue
			}
			dayByIndex[len(slots)] = days[i].Key
			slots = append(slots, domain.QueueSlot{Weekday: days[i].Weekday, TimeOfDay: t})
		}
	}
	return slots, days, dayByIndex
}

func newWeekdayRows() []weekdayRow {
	return append([]weekdayRow(nil), weekdayOrder...)
}

func setDayError(days []weekdayRow, key, msg string) {
	for i := range days {
		if days[i].Key == key && days[i].Error == "" {
			days[i].Error = msg
			return
		}
	}
}

func dayKey(wd time.Weekday) string {
	switch wd {
	case time.Monday:
		return "mon"
	case time.Tuesday:
		return "tue"
	case time.Wednesday:
		return "wed"
	case time.Thursday:
		return "thu"
	case time.Friday:
		return "fri"
	case time.Saturday:
		return "sat"
	default:
		return "sun"
	}
}

func (s *Server) requestChannel(w http.ResponseWriter, r *http.Request) (domain.Channel, bool) {
	id, ok := s.requestChannelID(w, r)
	if !ok {
		return domain.Channel{}, false
	}
	ch, err := s.Service.GetChannel(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			s.userError(w, r, http.StatusNotFound, "That channel no longer exists.")
		} else {
			s.serverError(w, r, err)
		}
		return domain.Channel{}, false
	}
	return ch, true
}

func (s *Server) requestChannelID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	if s.Service == nil {
		s.userError(w, r, http.StatusServiceUnavailable, "Channels are not available right now.")
		return 0, false
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.userError(w, r, http.StatusBadRequest, "Invalid channel id.")
		return 0, false
	}
	return id, true
}

// safeAvatarURL only allows https avatars; everything else gets initials.
func safeAvatarURL(raw string) string {
	if !strings.HasPrefix(raw, "https://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return raw
}

func initials(name string) string {
	words := strings.Fields(strings.TrimSpace(name))
	if len(words) == 0 {
		return "?"
	}
	first := []rune(words[0])
	if len(first) == 0 {
		return "?"
	}
	out := strings.ToUpper(string(first[0]))
	if len(words) > 1 {
		last := []rune(words[len(words)-1])
		if len(last) > 0 {
			out += strings.ToUpper(string(last[0]))
		}
	}
	return out
}

func networkLabel(n domain.Network) string {
	switch n {
	case domain.NetworkX:
		return "X"
	case domain.NetworkFacebookPage:
		return "Facebook Page"
	case domain.NetworkInstagram:
		return "Instagram"
	case domain.NetworkThreads:
		return "Threads"
	default:
		return string(n)
	}
}

func reconnectURL(n domain.Network) string {
	switch n {
	case domain.NetworkX:
		return "/oauth/x/start"
	case domain.NetworkFacebookPage, domain.NetworkInstagram:
		return "/oauth/meta/start"
	case domain.NetworkThreads:
		return "/oauth/threads/start"
	default:
		return ""
	}
}
