package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/db/dbtest"
	"github.com/spacingmind/lazypost/internal/domain"
)

// fixedNow is a Monday 00:30 UTC; queue tests below use Asia/Ho_Chi_Minh
// (UTC+7) Mon-Fri 09:00/15:00 slots, whose next free slot is Monday 09:00
// local == 02:00 UTC.
var fixedNow = time.Date(2026, 3, 2, 0, 30, 0, 0, time.UTC)

// recSink records emitted events.
type recSink struct {
	mu     sync.Mutex
	events []domain.Event
}

func (r *recSink) Emit(_ context.Context, ev domain.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

func (r *recSink) types() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.events))
	for i, e := range r.events {
		out[i] = e.Type
	}
	return out
}

// fakeFetcher stands in for the SSRF-safe client of the wiring sub-task.
type fakeFetcher struct {
	body  []byte
	ctype string
	err   error

	mu        sync.Mutex
	gotURL    string
	gotMax    int64
	gotCalled int
}

func (f *fakeFetcher) Fetch(ctx context.Context, rawURL string, maxBytes int64) (io.ReadCloser, string, error) {
	f.mu.Lock()
	f.gotURL, f.gotMax, f.gotCalled = rawURL, maxBytes, f.gotCalled+1
	body, ctype, err := f.body, f.ctype, f.err
	f.mu.Unlock()
	if err != nil {
		return nil, "", err
	}
	return io.NopCloser(bytes.NewReader(body)), ctype, nil
}

func newEngine(t *testing.T) (*Engine, *sql.DB, *recSink, *fakeFetcher) {
	t.Helper()
	st, d := dbtest.OpenDB(t)
	key := sha256.Sum256([]byte("lazypost test key"))
	box, err := crypto.NewBox(key[:])
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MediaDir:       filepath.Join(t.TempDir(), "media"),
		MaxUploadBytes: 1 << 20, // 1 MiB
	}
	sink := &recSink{}
	fetcher := &fakeFetcher{}
	e := New(st, box, cfg, sink, fetcher)
	e.now = func() time.Time { return fixedNow }
	return e, d, sink, fetcher
}

func seedChannel(t *testing.T, ctx context.Context, e *Engine, network domain.Network, status domain.ChannelStatus) domain.Channel {
	t.Helper()
	ch, err := e.store.UpsertChannel(ctx, domain.Channel{
		Network: network, DisplayName: "ch-" + string(network) + "-" + fmt.Sprint(status),
		ExternalID: string(network) + "-" + fmt.Sprint(status), Timezone: "Asia/Ho_Chi_Minh",
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status != domain.ChannelConnected {
		if err := e.store.SetChannelStatus(ctx, ch.ID, status); err != nil {
			t.Fatal(err)
		}
		ch.Status = status
	}
	return ch
}

// pngBytes builds a real, decodable PNG of w x h.
func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// upload returns the id of a stored image.
func upload(t *testing.T, ctx context.Context, e *Engine, data []byte) domain.Media {
	t.Helper()
	m, err := e.UploadMedia(ctx, bytes.NewReader(data), "test.png")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func hcmSlots(t *testing.T) []domain.QueueSlot {
	t.Helper()
	var slots []domain.QueueSlot
	for _, wd := range []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday} {
		slots = append(slots,
			domain.QueueSlot{Weekday: wd, TimeOfDay: "09:00"},
			domain.QueueSlot{Weekday: wd, TimeOfDay: "15:00"},
		)
	}
	return slots
}

var _ = db.DefaultWorkspaceID // used by helpers in other test files
