package api

import (
	"net/http"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

func (h *handler) handleListChannels(w http.ResponseWriter, r *http.Request) {
	channels, err := h.svc.ListChannels(r.Context())
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	out := make([]channelDTO, 0, len(channels))
	for _, c := range channels {
		out = append(out, channelDTOFrom(c))
	}
	h.writeJSON(w, http.StatusOK, out)
}

func (h *handler) handleGetChannel(w http.ResponseWriter, r *http.Request) {
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	channel, err := h.svc.GetChannel(r.Context(), id)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeJSON(w, http.StatusOK, channelDTOFrom(channel))
}

func (h *handler) handleGetQueue(w http.ResponseWriter, r *http.Request) {
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	slots, err := h.svc.GetQueue(r.Context(), id)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeJSON(w, http.StatusOK, queueResponse(slots))
}

func (h *handler) handlePutQueue(w http.ResponseWriter, r *http.Request) {
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	var req putQueueRequest
	if herr := h.decodeJSON(w, r, &req); herr != nil {
		h.writeError(w, r, herr)
		return
	}
	slots := make([]domain.QueueSlot, 0, len(req.Slots))
	for _, s := range req.Slots {
		slots = append(slots, domain.QueueSlot{
			Weekday:   time.Weekday(s.Weekday),
			TimeOfDay: s.Time,
		})
	}
	updated, err := h.svc.SetQueue(r.Context(), id, slots)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeJSON(w, http.StatusOK, queueResponse(updated))
}

func (h *handler) handleNextSlot(w http.ResponseWriter, r *http.Request) {
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	next, err := h.svc.NextFreeSlot(r.Context(), id)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeJSON(w, http.StatusOK, nextSlotDTO{NextAt: timeUTC(next)})
}

func queueResponse(slots []domain.QueueSlot) queueDTO {
	out := make([]queueSlotDTO, 0, len(slots))
	for _, s := range slots {
		out = append(out, queueSlotDTOFrom(s))
	}
	return queueDTO{Slots: out}
}
