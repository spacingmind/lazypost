package db

import (
	"bytes"
	"context"
	"encoding/base64"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/domain"
)

// newStore opens a fresh migrated temp-file database and wraps it in a Store.
func newStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	d, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}
	return NewStore(d), ctx
}

// seedChannels returns three distinct channels for posts that need more
// targets than one channel allows (post_targets is unique per (post, channel)).
func seedChannels(t *testing.T, ctx context.Context, s *Store) []domain.Channel {
	t.Helper()
	networks := []domain.Network{domain.NetworkX, domain.NetworkFacebookPage, domain.NetworkInstagram}
	var out []domain.Channel
	for i, n := range networks {
		ch, err := s.UpsertChannel(ctx, domain.Channel{
			Network: n, DisplayName: "ch-" + string(n), ExternalID: strconv.Itoa(i + 1),
			Timezone: "UTC", MetaJSON: "{}",
		}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ch)
	}
	return out
}

func insertPost(t *testing.T, ctx context.Context, s *Store, status domain.PostStatus, channels ...domain.Channel) domain.Post {
	t.Helper()
	p := domain.Post{Status: status, BaseText: "hello"}
	if err := s.InsertPost(ctx, &p); err != nil {
		t.Fatal(err)
	}
	targets := make([]domain.Target, len(channels))
	for i, ch := range channels {
		targets[i] = domain.Target{PostID: p.ID, ChannelID: ch.ID, Status: domain.TargetPending}
	}
	if err := s.InsertTargets(ctx, p.ID, targets); err != nil {
		t.Fatal(err)
	}
	return p
}

func setTargetStatus(t *testing.T, ctx context.Context, s *Store, targetID int64, st domain.TargetStatus) {
	t.Helper()
	if _, err := s.exec(ctx, `UPDATE post_targets SET status = ? WHERE id = ?`, string(st), targetID); err != nil {
		t.Fatal(err)
	}
}

func postStatus(t *testing.T, ctx context.Context, s *Store, postID int64) domain.PostStatus {
	t.Helper()
	var st string
	if err := s.queryRow(ctx, `SELECT status FROM posts WHERE id = ?`, postID).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return domain.PostStatus(st)
}

// TestPostStatusRecompute walks the target-status combination table: every
// rule of RecomputePostStatus, in order.
func TestPostStatusRecompute(t *testing.T) {
	s, ctx := newStore(t)
	chans := seedChannels(t, ctx, s)

	cases := []struct {
		name     string
		statuses []domain.TargetStatus
		initial  domain.PostStatus // posts.status before the target change
		want     domain.PostStatus
	}{
		{"all pending -> draft", []domain.TargetStatus{domain.TargetPending, domain.TargetPending}, domain.PostDraft, domain.PostDraft},
		{"scheduled remainder keeps queued as set", []domain.TargetStatus{domain.TargetScheduled, domain.TargetScheduled}, domain.PostQueued, domain.PostQueued},
		{"scheduled remainder keeps scheduled as set", []domain.TargetStatus{domain.TargetScheduled, domain.TargetPublished}, domain.PostScheduled, domain.PostScheduled},
		{"all published -> published", []domain.TargetStatus{domain.TargetPublished, domain.TargetPublished}, domain.PostPublishing, domain.PostPublished},
		{"any publishing -> publishing", []domain.TargetStatus{domain.TargetPublishing, domain.TargetPublished}, domain.PostScheduled, domain.PostPublishing},
		{"publishing wins over scheduled", []domain.TargetStatus{domain.TargetPublishing, domain.TargetScheduled}, domain.PostScheduled, domain.PostPublishing},
		{"published + failed -> partially_failed", []domain.TargetStatus{domain.TargetPublished, domain.TargetFailed}, domain.PostPublishing, domain.PostPartiallyFailed},
		{"all failed -> failed", []domain.TargetStatus{domain.TargetFailed, domain.TargetFailed}, domain.PostPublishing, domain.PostFailed},
		{"all canceled -> canceled", []domain.TargetStatus{domain.TargetCanceled, domain.TargetCanceled}, domain.PostScheduled, domain.PostCanceled},
		{"published + canceled -> canceled", []domain.TargetStatus{domain.TargetPublished, domain.TargetCanceled}, domain.PostPublishing, domain.PostCanceled},
		{"failed + canceled -> canceled", []domain.TargetStatus{domain.TargetFailed, domain.TargetCanceled}, domain.PostPublishing, domain.PostCanceled},
		{"published + failed + canceled -> partially_failed", []domain.TargetStatus{domain.TargetPublished, domain.TargetFailed, domain.TargetCanceled}, domain.PostPublishing, domain.PostPartiallyFailed},
		{"failed + scheduled keeps scheduled as set", []domain.TargetStatus{domain.TargetFailed, domain.TargetScheduled}, domain.PostScheduled, domain.PostScheduled},
		{"retry backoff: scheduled after publishing -> scheduled", []domain.TargetStatus{domain.TargetScheduled}, domain.PostPublishing, domain.PostScheduled},
		{"retried failed target after partial failure -> scheduled", []domain.TargetStatus{domain.TargetPublished, domain.TargetScheduled}, domain.PostPartiallyFailed, domain.PostScheduled},
		{"retried failed targets after failure -> scheduled", []domain.TargetStatus{domain.TargetScheduled, domain.TargetScheduled}, domain.PostFailed, domain.PostScheduled},
		{"outstanding scheduled beats published+failed", []domain.TargetStatus{domain.TargetPublished, domain.TargetFailed, domain.TargetScheduled}, domain.PostPublishing, domain.PostScheduled},
		{"single publishing target", []domain.TargetStatus{domain.TargetPublishing}, domain.PostQueued, domain.PostPublishing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			targets := make([]domain.Channel, len(tc.statuses))
			copy(targets, chans)
			p := insertPost(t, ctx, s, tc.initial, targets...)
			full, err := s.PostByID(ctx, p.ID)
			if err != nil {
				t.Fatal(err)
			}
			for i, target := range full.Targets {
				setTargetStatus(t, ctx, s, target.ID, tc.statuses[i])
			}
			if err := s.RecomputePostStatus(ctx, nil, p.ID); err != nil {
				t.Fatal(err)
			}
			if got := postStatus(t, ctx, s, p.ID); got != tc.want {
				t.Fatalf("recompute: got %s, want %s", got, tc.want)
			}
		})
	}
}

// TestChannelTokensEncryptedAtRest proves the stored blobs are ciphertext:
// the raw column bytes contain no plaintext, and reading them back yields a
// blob the caller can open with the documented associated data.
func TestChannelTokensEncryptedAtRest(t *testing.T) {
	s, ctx := newStore(t)
	box, err := crypto.NewBox(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	const accessSecret = "x-access-token-super-secret"
	const refreshSecret = "x-refresh-token-super-secret"
	exp := time.Now().Add(time.Hour).Truncate(time.Second).UTC()
	accessEnc, err := box.SealString(accessSecret, "channel-token")
	if err != nil {
		t.Fatal(err)
	}
	refreshEnc, err := box.SealString(refreshSecret, "channel-refresh")
	if err != nil {
		t.Fatal(err)
	}
	ch, err := s.UpsertChannel(ctx, domain.Channel{
		Network: domain.NetworkX, DisplayName: "main", ExternalID: "ext-1",
		Timezone: "Asia/Ho_Chi_Minh", MetaJSON: `{}`, TokenExpiresAt: &exp,
	}, accessEnc, refreshEnc)
	if err != nil {
		t.Fatal(err)
	}

	// Raw column bytes must not contain the plaintext.
	var rawAccess, rawRefresh []byte
	if err := s.queryRow(ctx, `SELECT access_token_enc, refresh_token_enc FROM channels WHERE id = ?`, ch.ID).
		Scan(&rawAccess, &rawRefresh); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawAccess, []byte(accessSecret)) || bytes.Contains(rawRefresh, []byte(refreshSecret)) {
		t.Fatal("token columns leak plaintext")
	}
	if len(rawAccess) == 0 || len(rawRefresh) == 0 {
		t.Fatal("token blobs missing")
	}

	// The store returns the blobs; the caller decrypts with the convention.
	gotAccess, gotRefresh, gotExp, err := s.ChannelTokens(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotAccess, rawAccess) || !bytes.Equal(gotRefresh, rawRefresh) {
		t.Fatal("ChannelTokens must return the stored blobs unchanged")
	}
	pt, err := box.OpenString(gotAccess, "channel-token")
	if err != nil || pt != accessSecret {
		t.Fatalf("open access: %q %v", pt, err)
	}
	pt, err = box.OpenString(gotRefresh, "channel-refresh")
	if err != nil || pt != refreshSecret {
		t.Fatalf("open refresh: %q %v", pt, err)
	}
	if gotExp == nil || !gotExp.Equal(exp) {
		t.Fatalf("token expiry: got %v, want %v", gotExp, exp)
	}

	// SaveChannelTokens replaces the blobs.
	newEnc, err := box.SealString("rotated", "channel-token")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveChannelTokens(ctx, ch.ID, newEnc, nil, nil); err != nil {
		t.Fatal(err)
	}
	acc, ref, _, err := s.ChannelTokens(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(acc, newEnc) || ref != nil {
		t.Fatalf("save tokens: acc changed=%v ref=%v", !bytes.Equal(acc, newEnc), ref != nil)
	}
}

func TestUpsertChannelRoundtripAndStatus(t *testing.T) {
	s, ctx := newStore(t)
	ch1, err := s.UpsertChannel(ctx, domain.Channel{
		Network: domain.NetworkInstagram, DisplayName: "photos", Handle: "@photos",
		ExternalID: "ig-9", AvatarURL: "https://cdn/x.png", MetaJSON: `{"page_id":"7"}`,
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Same (network, external_id) updates instead of duplicating.
	ch2, err := s.UpsertChannel(ctx, domain.Channel{
		Network: domain.NetworkInstagram, DisplayName: "photos2", Handle: "@photos2",
		ExternalID: "ig-9", MetaJSON: `{"page_id":"8"}`,
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ch2.ID != ch1.ID || ch2.DisplayName != "photos2" || ch2.Handle != "@photos2" {
		t.Fatalf("upsert did not update in place: %+v vs %+v", ch1, ch2)
	}
	if ch2.Status != domain.ChannelConnected {
		t.Fatalf("upsert must reset status to connected, got %s", ch2.Status)
	}
	list, err := s.ListChannels(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListChannels = %d, %v", len(list), err)
	}
	if err := s.SetChannelStatus(ctx, ch1.ID, domain.ChannelNeedsReauth); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetChannel(ctx, ch1.ID)
	if err != nil || got.Status != domain.ChannelNeedsReauth {
		t.Fatalf("status: %s %v", got.Status, err)
	}
	if err := s.SetChannelTimezone(ctx, ch1.ID, "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetChannel(ctx, ch1.ID)
	if err != nil || got.Timezone != "Europe/Berlin" {
		t.Fatalf("timezone: %q %v", got.Timezone, err)
	}
	if _, err := s.GetChannel(ctx, 4242); err == nil {
		t.Fatal("missing channel must be ErrNotFound")
	}
}

func TestQueueSlotsReplace(t *testing.T) {
	s, ctx := newStore(t)
	ch := seedChannels(t, ctx, s)[0]
	set := []domain.QueueSlot{
		{Weekday: time.Monday, TimeOfDay: "09:00"},
		{Weekday: time.Friday, TimeOfDay: "15:00"},
	}
	stored, err := s.ReplaceQueueSlots(ctx, ch.ID, set)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || stored[0].ID == 0 || stored[0].ChannelID != ch.ID {
		t.Fatalf("stored slots: %+v", stored)
	}
	list, err := s.ListQueueSlots(ctx, ch.ID)
	if err != nil || len(list) != 2 || list[0].Weekday != time.Monday || list[1].TimeOfDay != "15:00" {
		t.Fatalf("list slots: %+v %v", list, err)
	}
	// Replace clears the old set.
	if _, err := s.ReplaceQueueSlots(ctx, ch.ID, []domain.QueueSlot{{Weekday: time.Sunday, TimeOfDay: "10:30"}}); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListQueueSlots(ctx, ch.ID)
	if len(list) != 1 || list[0].TimeOfDay != "10:30" {
		t.Fatalf("replace must clear: %+v", list)
	}
}

func TestListPostsPaginationAndCalendar(t *testing.T) {
	s, ctx := newStore(t)
	ch := seedChannels(t, ctx, s)[0]
	// Three scheduled posts on consecutive days, inserted out of order.
	day := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	mk := func(i int) domain.Post {
		at := day.Add(time.Duration(24*i) * time.Hour)
		p := domain.Post{Status: domain.PostScheduled, BaseText: "p", ScheduledAt: &at}
		if err := s.InsertPost(ctx, &p); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertTargets(ctx, p.ID, []domain.Target{{PostID: p.ID, ChannelID: ch.ID, Status: domain.TargetScheduled, NextAttemptAt: &at}}); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mk(2) // id 1, Mar 4
	mk(0) // id 2, Mar 2
	mk(1) // id 3, Mar 3

	// id desc: page of 2, then the last one.
	page1, cur, err := s.ListPosts(ctx, PostFilter{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != 2 || page1[0].ID != 3 || page1[1].ID != 2 || cur == "" {
		t.Fatalf("page1: ids %v cur %q", ids(page1), cur)
	}
	page2, cur, err := s.ListPosts(ctx, PostFilter{Limit: 2, Cursor: mustCursor(t, cur)})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2) != 1 || page2[0].ID != 1 || cur != "" {
		t.Fatalf("page2: ids %v cur %q", ids(page2), cur)
	}

	// Calendar range ordered by scheduled_at asc.
	from := day.Add(-time.Hour)
	to := day.Add(25 * time.Hour) // Mar 2 + Mar 3 only
	cal, cur, err := s.ListPosts(ctx, PostFilter{Limit: 10, From: &from, To: &to, Calendar: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(cal) != 2 || cal[0].ID != 2 || cal[1].ID != 3 || cur != "" {
		t.Fatalf("calendar: ids %v cur %q", ids(cal), cur)
	}
	// Every returned post carries its targets.
	if len(cal[0].Targets) != 1 || cal[0].Targets[0].ChannelID != ch.ID {
		t.Fatalf("targets not attached: %+v", cal[0].Targets)
	}

	// Filters: by channel and by status.
	got, _, err := s.ListPosts(ctx, PostFilter{Limit: 10, ChannelID: ch.ID})
	if err != nil || len(got) != 3 {
		t.Fatalf("channel filter: %d %v", len(got), err)
	}
	got, _, err = s.ListPosts(ctx, PostFilter{Limit: 10, Statuses: []domain.PostStatus{domain.PostDraft}})
	if err != nil || len(got) != 0 {
		t.Fatalf("status filter: %d %v", len(got), err)
	}

	// A bogus cursor is rejected loudly by the decoder, and a kind mismatch
	// (id cursor on a calendar list) is ignored rather than misapplied.
	if _, err := DecodePostCursor(base64.RawURLEncoding.EncodeToString([]byte("junk"))); err == nil {
		t.Fatal("malformed cursor must error")
	}
	calCursor := mustCursor(t, encodePostCursor(PostCursor{ID: 3})) // id-desc cursor
	got, _, err = s.ListPosts(ctx, PostFilter{Limit: 10, From: &from, To: &to, Calendar: true, Cursor: calCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("mismatched cursor kind must not filter: %d posts", len(got))
	}
}

func ids(posts []domain.Post) []int64 {
	out := make([]int64, len(posts))
	for i, p := range posts {
		out[i] = p.ID
	}
	return out
}

func mustCursor(t *testing.T, raw string) *PostCursor {
	t.Helper()
	if raw == "" {
		return nil
	}
	c, err := DecodePostCursor(raw)
	if err != nil {
		t.Fatalf("decode cursor %q: %v", raw, err)
	}
	return &c
}

func TestPostByIdempotencyKey(t *testing.T) {
	s, ctx := newStore(t)
	p := domain.Post{Status: domain.PostDraft, BaseText: "a", IdempotencyKey: "abc"}
	if err := s.InsertPost(ctx, &p); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.PostByIdempotencyKey(ctx, "abc")
	if err != nil || !found || got.ID != p.ID {
		t.Fatalf("lookup: found=%v id=%d err=%v", found, got.ID, err)
	}
	if _, found, err := s.PostByIdempotencyKey(ctx, "other"); err != nil || found {
		t.Fatalf("miss: found=%v err=%v", found, err)
	}
	// The unique index rejects a second post with the same key.
	p2 := domain.Post{Status: domain.PostDraft, BaseText: "b", IdempotencyKey: "abc"}
	if err := s.InsertPost(ctx, &p2); err == nil {
		t.Fatal("duplicate idempotency key must violate the unique index")
	}
}

func TestCancelAndRetryTargets(t *testing.T) {
	s, ctx := newStore(t)
	chans := seedChannels(t, ctx, s)
	p := insertPost(t, ctx, s, domain.PostScheduled, chans[0], chans[1])
	full, err := s.PostByID(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	setTargetStatus(t, ctx, s, full.Targets[0].ID, domain.TargetFailed)
	at := time.Now().UTC().Add(time.Minute).Truncate(time.Second)
	n, err := s.RetryFailedTargets(ctx, p.ID, at)
	if err != nil || n != 1 {
		t.Fatalf("retry: n=%d err=%v", n, err)
	}
	n, err = s.RetryFailedTargets(ctx, p.ID, at) // nothing failed anymore
	if err != nil || n != 0 {
		t.Fatalf("retry again: n=%d err=%v", n, err)
	}
	full, err = s.PostByID(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if full.Targets[0].Status != domain.TargetScheduled || full.Targets[0].NextAttemptAt == nil || !full.Targets[0].NextAttemptAt.Equal(at) {
		t.Fatalf("retried target: %+v", full.Targets[0])
	}
	n, err = s.CancelNotPublishedTargets(ctx, p.ID)
	if err != nil || n != 2 {
		t.Fatalf("cancel: n=%d err=%v", n, err)
	}
	full, _ = s.PostByID(ctx, p.ID)
	for _, tg := range full.Targets {
		if tg.Status != domain.TargetCanceled {
			t.Fatalf("target not canceled: %+v", tg)
		}
	}
}

func TestLabelsCRUD(t *testing.T) {
	s, ctx := newStore(t)
	l := domain.Label{Name: "campaign", Color: "#ff0"}
	if err := s.InsertLabel(ctx, &l); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.LabelByName(ctx, "campaign")
	if err != nil || !found || got.ID != l.ID {
		t.Fatalf("by name: %+v %v", got, err)
	}
	if err := s.UpdateLabel(ctx, l.ID, "campaign2", "#00f"); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListLabels(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "campaign2" {
		t.Fatalf("list: %+v %v", list, err)
	}
	if err := s.DeleteLabel(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteLabel(ctx, l.ID); err == nil {
		t.Fatal("second delete must be ErrNotFound")
	}
}

func TestTokensStore(t *testing.T) {
	s, ctx := newStore(t)
	tok, err := s.InsertAPIToken(ctx, "ci", "lzp_abcd", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	if tok.Prefix != "lzp_abcd" {
		t.Fatalf("prefix: %q", tok.Prefix)
	}
	got, err := s.TokenByHash(ctx, "hash-1")
	if err != nil || got.ID != tok.ID {
		t.Fatalf("by hash: %+v %v", got, err)
	}
	if err := s.TouchToken(ctx, tok.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err = s.TokenByHash(ctx, "hash-1")
	if err != nil || got.LastUsedAt == nil {
		t.Fatal("touch did not record last_used_at")
	}
	if err := s.RevokeToken(ctx, tok.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err = s.TokenByHash(ctx, "hash-1")
	if err != nil || got.RevokedAt == nil {
		t.Fatal("revoke did not set revoked_at")
	}
	list, err := s.ListTokens(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %d %v", len(list), err)
	}
}

func TestWebhooksStore(t *testing.T) {
	s, ctx := newStore(t)
	wh, err := s.InsertWebhook(ctx, "https://example.com/hook", []byte{1, 2, 3}, "*", true)
	if err != nil {
		t.Fatal(err)
	}
	if !wh.Active || len(wh.Events) != 1 || wh.Events[0] != "*" {
		t.Fatalf("stored: %+v", wh)
	}
	sec, err := s.WebhookSecret(ctx, wh.ID)
	if err != nil || len(sec) != 3 {
		t.Fatalf("secret: %v %v", sec, err)
	}
	updated, err := s.UpdateWebhook(ctx, wh.ID, "https://example.com/2", "post.created,post.deleted", false)
	if err != nil || updated.Active || updated.Events[0] != "post.created" {
		t.Fatalf("updated: %+v %v", updated, err)
	}
	list, err := s.ListWebhooks(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %d %v", len(list), err)
	}
	if err := s.DeleteWebhook(ctx, wh.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WebhookByID(ctx, wh.ID); err == nil {
		t.Fatal("deleted webhook must be gone")
	}
}

func TestMediaCRUD(t *testing.T) {
	s, ctx := newStore(t)
	m := domain.Media{Path: "2026/12/abc.jpg", OriginalName: "a.jpg", Mime: "image/jpeg",
		Size: 10, Width: 1, Height: 1, Checksum: "abc", SourceURL: ""}
	if err := s.InsertMedia(ctx, &m); err != nil {
		t.Fatal(err)
	}
	got, err := s.MediaByID(ctx, m.ID)
	if err != nil || got.Checksum != "abc" || got.WorkspaceID != DefaultWorkspaceID {
		t.Fatalf("by id: %+v %v", got, err)
	}
	dup, found, err := s.MediaByChecksum(ctx, "abc")
	if err != nil || !found || dup.ID != m.ID {
		t.Fatalf("by checksum: %+v %v", dup, err)
	}
	if _, found, _ := s.MediaByChecksum(ctx, "zzz"); found {
		t.Fatal("unknown checksum must not be found")
	}
}
