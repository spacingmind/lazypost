package db

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// Post, target and relation repositories.

const postCols = `id, workspace_id, status, base_text, scheduled_at, idempotency_key, created_at, updated_at`

func scanPost(sc interface{ Scan(...any) error }) (domain.Post, error) {
	var (
		p       domain.Post
		status  string
		sched   sql.NullInt64
		idem    sql.NullString
		created int64
		updated int64
	)
	err := sc.Scan(&p.ID, &p.WorkspaceID, &status, &p.BaseText, &sched, &idem, &created, &updated)
	if err != nil {
		return domain.Post{}, err
	}
	p.Status = domain.PostStatus(status)
	p.ScheduledAt = timePtr(sched)
	p.IdempotencyKey = idem.String
	p.CreatedAt = timeFromUnix(created)
	p.UpdatedAt = timeFromUnix(updated)
	return p, nil
}

// InsertPost inserts a post row and fills back ID and timestamps.
func (s *Store) InsertPost(ctx context.Context, p *domain.Post) error {
	now := nowUTC()
	var idem any
	if p.IdempotencyKey != "" {
		idem = p.IdempotencyKey
	}
	res, err := s.exec(ctx, `INSERT INTO posts (workspace_id, status, base_text, scheduled_at, idempotency_key, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		DefaultWorkspaceID, string(p.Status), p.BaseText, unixArg(p.ScheduledAt), idem, unix(now), unix(now))
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	p.ID = id
	p.WorkspaceID = DefaultWorkspaceID
	p.CreatedAt = now
	p.UpdatedAt = now
	return nil
}

// PostByID returns the post with its targets, media and labels, or
// domain.ErrNotFound.
func (s *Store) PostByID(ctx context.Context, id int64) (domain.Post, error) {
	p, err := scanPost(s.queryRow(ctx, `SELECT `+postCols+` FROM posts WHERE id = ?`, id))
	if err != nil {
		return domain.Post{}, notFound("get post", err)
	}
	posts := []domain.Post{p}
	if err := s.attachChildren(ctx, posts); err != nil {
		return domain.Post{}, err
	}
	return posts[0], nil
}

// PostByIdempotencyKey returns the post previously created with this key.
// found is false when no post carries it.
func (s *Store) PostByIdempotencyKey(ctx context.Context, key string) (domain.Post, bool, error) {
	p, err := scanPost(s.queryRow(ctx,
		`SELECT `+postCols+` FROM posts WHERE workspace_id = ? AND idempotency_key = ?`, DefaultWorkspaceID, key))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Post{}, false, nil
		}
		return domain.Post{}, false, err
	}
	posts := []domain.Post{p}
	if err := s.attachChildren(ctx, posts); err != nil {
		return domain.Post{}, false, err
	}
	return posts[0], true, nil
}

// UpdatePostText replaces the base text.
func (s *Store) UpdatePostText(ctx context.Context, id int64, text string) error {
	return s.execAffected(ctx, "update post text",
		`UPDATE posts SET base_text = ?, updated_at = ? WHERE id = ?`, text, unix(nowUTC()), id)
}

// SetPostStatus sets the aggregate status directly (the service does this on
// scheduling transitions; every target change should instead go through
// RecomputePostStatus).
func (s *Store) SetPostStatus(ctx context.Context, id int64, st domain.PostStatus) error {
	return s.execAffected(ctx, "set post status",
		`UPDATE posts SET status = ?, updated_at = ? WHERE id = ?`, string(st), unix(nowUTC()), id)
}

// SetPostScheduledAt sets (or, with nil, clears) posts.scheduled_at.
func (s *Store) SetPostScheduledAt(ctx context.Context, id int64, at *time.Time) error {
	return s.execAffected(ctx, "set post schedule",
		`UPDATE posts SET scheduled_at = ?, updated_at = ? WHERE id = ?`, unixArg(at), unix(nowUTC()), id)
}

// ReviewState returns the post's aggregate status together with the mode
// requested at creation and the rejection note (both empty for other posts).
func (s *Store) ReviewState(ctx context.Context, id int64) (status domain.PostStatus, requestedMode, note string, err error) {
	var st string
	err = s.queryRow(ctx, `SELECT status, requested_mode, review_note FROM posts WHERE id = ?`, id).
		Scan(&st, &requestedMode, &note)
	if err != nil {
		return "", "", "", notFound("get review state", err)
	}
	return domain.PostStatus(st), requestedMode, note, nil
}

// SetPendingReview moves a freshly created post into review and remembers the
// mode the caller asked for (now, schedule or queue). The targets keep the
// schedule assigned at creation: only their claim is blocked until approval.
func (s *Store) SetPendingReview(ctx context.Context, id int64, requestedMode string) error {
	return s.execAffected(ctx, "set post pending review",
		`UPDATE posts SET status = ?, requested_mode = ?, updated_at = ? WHERE id = ?`,
		string(domain.PostPendingReview), requestedMode, unix(nowUTC()), id)
}

// SetApprovedStatus applies the requested mode after approval: queue posts go
// back to queued, everything else to scheduled. scheduled_at and every target
// next_attempt_at are left untouched.
func (s *Store) SetApprovedStatus(ctx context.Context, id int64, st domain.PostStatus) error {
	return s.execAffected(ctx, "approve post",
		`UPDATE posts SET status = ?, requested_mode = '', updated_at = ? WHERE id = ?`,
		string(st), unix(nowUTC()), id)
}

// SetRejected marks a post rejected and stores the reviewer's note.
func (s *Store) SetRejected(ctx context.Context, id int64, note string) error {
	return s.execAffected(ctx, "reject post",
		`UPDATE posts SET status = ?, review_note = ?, requested_mode = '', updated_at = ? WHERE id = ?`,
		string(domain.PostRejected), note, unix(nowUTC()), id)
}

// ReleaseReviewTargets puts the scheduled targets of a rejected post back to
// pending and clears next_attempt_at, freeing the queue slot they occupied.
func (s *Store) ReleaseReviewTargets(ctx context.Context, postID int64) (int64, error) {
	res, err := s.exec(ctx,
		`UPDATE post_targets SET status = 'pending', next_attempt_at = NULL, updated_at = ?
		 WHERE post_id = ? AND status = 'scheduled'`, unix(nowUTC()), postID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeletePost removes the post; targets, media links and label links cascade.
func (s *Store) DeletePost(ctx context.Context, id int64) error {
	return s.execAffected(ctx, "delete post", `DELETE FROM posts WHERE id = ?`, id)
}

// execAffected runs an UPDATE/DELETE and maps "0 rows" to domain.ErrNotFound.
func (s *Store) execAffected(ctx context.Context, what, q string, args ...any) error {
	res, err := s.exec(ctx, q, args...)
	if err != nil {
		return err
	}
	return affected(res, what)
}

// ---------------------------------------------------------------------------
// Targets

func scanTarget(sc interface{ Scan(...any) error }) (domain.Target, error) {
	var (
		t        domain.Target
		postID   int64
		status   string
		override sql.NullString
		next     sql.NullInt64
		pub      sql.NullInt64
		created  int64
		updated  int64
	)
	err := sc.Scan(&t.ID, &postID, &t.ChannelID, &override, &status, &t.ExternalID, &t.ExternalURL,
		&t.Attempts, &t.LastError, &next, &pub, &created, &updated, &t.ReplyControl)
	if err != nil {
		return domain.Target{}, err
	}
	t.PostID = postID
	t.TextOverride = strPtr(override)
	t.Status = domain.TargetStatus(status)
	t.NextAttemptAt = timePtr(next)
	t.PublishedAt = timePtr(pub)
	return t, nil
}

const targetCols = `id, post_id, channel_id, text_override, status, external_id, external_url,
	attempts, last_error, next_attempt_at, published_at, created_at, updated_at, reply_control`

// InsertTargets inserts one row per target (text override, status and
// next_attempt_at as given) and fills back IDs.
func (s *Store) InsertTargets(ctx context.Context, postID int64, targets []domain.Target) error {
	now := nowUTC()
	for i := range targets {
		t := &targets[i]
		res, err := s.exec(ctx, `INSERT INTO post_targets
			(post_id, channel_id, text_override, status, attempts, next_attempt_at, created_at, updated_at, reply_control)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			postID, t.ChannelID, strArg(t.TextOverride), string(t.Status), t.Attempts,
			unixArg(t.NextAttemptAt), unix(now), unix(now), t.ReplyControl)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		t.ID = id
		t.PostID = postID
	}
	return nil
}

// ReplaceTargets deletes every target of the post and inserts the given set.
// Only valid before anything has been published (the service enforces that);
// external ids and attempt history are lost by design.
func (s *Store) ReplaceTargets(ctx context.Context, postID int64, targets []domain.Target) error {
	if _, err := s.exec(ctx, `DELETE FROM post_targets WHERE post_id = ?`, postID); err != nil {
		return err
	}
	return s.InsertTargets(ctx, postID, targets)
}

// CancelNotPublishedTargets cancels every pending or scheduled target of the
// post and clears its next attempt. It returns how many targets were canceled.
func (s *Store) CancelNotPublishedTargets(ctx context.Context, postID int64) (int64, error) {
	res, err := s.exec(ctx,
		`UPDATE post_targets SET status = 'canceled', next_attempt_at = NULL, updated_at = ?
		 WHERE post_id = ? AND status IN ('pending', 'scheduled')`, unix(nowUTC()), postID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RetryFailedTargets re-queues every failed target for an immediate retry
// (status scheduled, next_attempt_at = at). A manual retry gets a fresh
// attempt budget (attempts = 0; the scheduler's audit events keep the history)
// so one transient error does not fail it again straight away; last_error is
// kept until the next attempt overwrites it. Targets that already carry an
// external id are never re-queued. It returns how many targets flipped.
func (s *Store) RetryFailedTargets(ctx context.Context, postID int64, at time.Time) (int64, error) {
	res, err := s.exec(ctx,
		`UPDATE post_targets SET status = 'scheduled', next_attempt_at = ?, attempts = 0, updated_at = ?
		 WHERE post_id = ? AND status = 'failed' AND external_id = ''`, unix(at), unix(nowUTC()), postID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// HasScheduledTargetAt reports whether the channel already has a target due
// exactly at slot instant at (queue slot occupancy).
func (s *Store) HasScheduledTargetAt(ctx context.Context, channelID int64, at time.Time) (bool, error) {
	return s.HasScheduledTargetAtExcept(ctx, channelID, at, 0)
}

// HasScheduledTargetAtExcept is HasScheduledTargetAt ignoring the targets of
// excludePostID (0 = none), so a post that is being edited keeps its own slot.
func (s *Store) HasScheduledTargetAtExcept(ctx context.Context, channelID int64, at time.Time, excludePostID int64) (bool, error) {
	var one int
	err := s.queryRow(ctx,
		`SELECT 1 FROM post_targets WHERE channel_id = ? AND status = 'scheduled' AND next_attempt_at = ? AND post_id <> ? LIMIT 1`,
		channelID, unix(at), excludePostID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ---------------------------------------------------------------------------
// Media and label relations

// ReplacePostMedia replaces the ordered set of media attached to the post.
// An empty mediaIDs clears the set.
func (s *Store) ReplacePostMedia(ctx context.Context, postID int64, mediaIDs []int64) error {
	if _, err := s.exec(ctx, `DELETE FROM post_media WHERE post_id = ?`, postID); err != nil {
		return err
	}
	for pos, id := range mediaIDs {
		if _, err := s.exec(ctx, `INSERT INTO post_media (post_id, media_id, position) VALUES (?, ?, ?)`, postID, id, pos); err != nil {
			return err
		}
	}
	return nil
}

// SetPostLabels replaces the set of labels attached to the post.
// An empty labelIDs clears the set.
func (s *Store) SetPostLabels(ctx context.Context, postID int64, labelIDs []int64) error {
	if _, err := s.exec(ctx, `DELETE FROM post_labels WHERE post_id = ?`, postID); err != nil {
		return err
	}
	for _, id := range labelIDs {
		if _, err := s.exec(ctx, `INSERT INTO post_labels (post_id, label_id) VALUES (?, ?)`, postID, id); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Listing

// PostFilter mirrors core.ListPostsFilter plus the decoded cursor.
type PostFilter struct {
	Statuses  []domain.PostStatus
	ChannelID int64
	LabelID   int64
	From, To  *time.Time // scheduled_at range, inclusive (calendar view)
	Calendar  bool       // order by scheduled_at asc instead of id desc
	Limit     int
	Cursor    *PostCursor
}

// PostCursor is the decoded form of the opaque list cursor.
type PostCursor struct {
	Calendar bool
	AtUnix   int64 // for calendar order: last seen (scheduled_at, ID) pair
	ID       int64 // for id-desc order: last seen id
}

// DecodePostCursor parses the opaque cursor returned by ListPosts.
func DecodePostCursor(s string) (PostCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return PostCursor{}, err
	}
	str := string(raw)
	switch {
	case strings.HasPrefix(str, "d"):
		id, err := strconv.ParseInt(str[1:], 10, 64)
		if err != nil || id <= 0 {
			return PostCursor{}, fmt.Errorf("malformed cursor")
		}
		return PostCursor{ID: id}, nil
	case strings.HasPrefix(str, "a"):
		atRaw, idRaw, ok := strings.Cut(str[1:], ",")
		if !ok {
			return PostCursor{}, fmt.Errorf("malformed cursor")
		}
		at, err := strconv.ParseInt(atRaw, 10, 64)
		if err != nil || at < 0 {
			return PostCursor{}, fmt.Errorf("malformed cursor")
		}
		id, err := strconv.ParseInt(idRaw, 10, 64)
		if err != nil || id <= 0 {
			return PostCursor{}, fmt.Errorf("malformed cursor")
		}
		return PostCursor{Calendar: true, AtUnix: at, ID: id}, nil
	}
	return PostCursor{}, fmt.Errorf("malformed cursor")
}

func encodePostCursor(c PostCursor) string {
	if c.Calendar {
		return base64.RawURLEncoding.EncodeToString([]byte("a" + strconv.FormatInt(c.AtUnix, 10) + "," + strconv.FormatInt(c.ID, 10)))
	}
	return base64.RawURLEncoding.EncodeToString([]byte("d" + strconv.FormatInt(c.ID, 10)))
}

// ListPosts returns one page of posts (with targets, media and labels).
// Order is id desc, or scheduled_at asc when Calendar (or the cursor says so).
// The second return value is the next page's opaque cursor, empty on the last page.
func (s *Store) ListPosts(ctx context.Context, f PostFilter) ([]domain.Post, string, error) {
	calendar := f.Calendar
	if f.Cursor != nil && f.Cursor.Calendar {
		calendar = true
	}
	var sb strings.Builder
	args := []any{DefaultWorkspaceID}
	sb.WriteString(`SELECT ` + postCols + ` FROM posts WHERE workspace_id = ?`)
	if len(f.Statuses) > 0 {
		sb.WriteString(` AND status IN (`)
		for i, st := range f.Statuses {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteByte('?')
			args = append(args, string(st))
		}
		sb.WriteByte(')')
	}
	if f.ChannelID != 0 {
		sb.WriteString(` AND id IN (SELECT post_id FROM post_targets WHERE channel_id = ?)`)
		args = append(args, f.ChannelID)
	}
	if f.LabelID != 0 {
		sb.WriteString(` AND id IN (SELECT post_id FROM post_labels WHERE label_id = ?)`)
		args = append(args, f.LabelID)
	}
	if f.From != nil {
		sb.WriteString(` AND scheduled_at >= ?`)
		args = append(args, unix(*f.From))
	}
	if f.To != nil {
		sb.WriteString(` AND scheduled_at <= ?`)
		args = append(args, unix(*f.To))
	}
	if f.Cursor != nil {
		if calendar && f.Cursor.Calendar {
			// The cursor ID is encoded together with the timestamp below.
			sb.WriteString(` AND (scheduled_at, id) > (?, ?)`)
			args = append(args, f.Cursor.AtUnix, f.Cursor.ID)
		} else if !calendar && !f.Cursor.Calendar {
			sb.WriteString(` AND id < ?`)
			args = append(args, f.Cursor.ID)
		}
	}
	if calendar {
		sb.WriteString(` ORDER BY scheduled_at ASC, id ASC`)
	} else {
		sb.WriteString(` ORDER BY id DESC`)
	}
	sb.WriteString(` LIMIT ?`)
	args = append(args, f.Limit+1)

	rows, err := s.query(ctx, sb.String(), args...)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = rows.Close() }()
	var posts []domain.Post
	for rows.Next() {
		p, err := scanPost(rows)
		if err != nil {
			return nil, "", err
		}
		posts = append(posts, p)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(posts) > f.Limit {
		posts = posts[:f.Limit]
		last := posts[len(posts)-1]
		c := PostCursor{ID: last.ID}
		if calendar {
			c.Calendar = true
			if last.ScheduledAt != nil {
				c.AtUnix = unix(*last.ScheduledAt)
			}
		}
		next = encodePostCursor(c)
	}
	if err := s.attachChildren(ctx, posts); err != nil {
		return nil, "", err
	}
	return posts, next, nil
}

// attachChildren loads targets, media and labels for every post in place.
func (s *Store) attachChildren(ctx context.Context, posts []domain.Post) error {
	if len(posts) == 0 {
		return nil
	}
	ids := make([]string, len(posts))
	args := make([]any, len(posts))
	for i, p := range posts {
		ids[i] = "?"
		args[i] = p.ID
	}
	in := strings.Join(ids, ",")

	// Targets.
	rows, err := s.query(ctx, `SELECT `+targetCols+` FROM post_targets WHERE post_id IN (`+in+`) ORDER BY id`, args...)
	if err != nil {
		return err
	}
	byPost := map[int64][]domain.Target{}
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			_ = rows.Close()
			return err
		}
		byPost[t.PostID] = append(byPost[t.PostID], t)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	// Media, ordered by position.
	rows, err = s.query(ctx, `SELECT pm.post_id, m.id, m.workspace_id, m.path, m.original_name, m.mime,
		m.size, m.width, m.height, m.checksum, m.source_url, m.created_at
		FROM post_media pm JOIN media m ON m.id = pm.media_id
		WHERE pm.post_id IN (`+in+`) ORDER BY pm.position`, args...)
	if err != nil {
		return err
	}
	mediaByPost := map[int64][]domain.Media{}
	for rows.Next() {
		var postID int64
		var m domain.Media
		var created int64
		if err := rows.Scan(&postID, &m.ID, &m.WorkspaceID, &m.Path, &m.OriginalName, &m.Mime,
			&m.Size, &m.Width, &m.Height, &m.Checksum, &m.SourceURL, &created); err != nil {
			_ = rows.Close()
			return err
		}
		m.CreatedAt = timeFromUnix(created)
		mediaByPost[postID] = append(mediaByPost[postID], m)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	// Labels, ordered by name for stable display.
	rows, err = s.query(ctx, `SELECT pl.post_id, l.id, l.workspace_id, l.name, l.color
		FROM post_labels pl JOIN labels l ON l.id = pl.label_id
		WHERE pl.post_id IN (`+in+`) ORDER BY l.name`, args...)
	if err != nil {
		return err
	}
	labelByPost := map[int64][]domain.Label{}
	for rows.Next() {
		var postID int64
		var l domain.Label
		if err := rows.Scan(&postID, &l.ID, &l.WorkspaceID, &l.Name, &l.Color); err != nil {
			_ = rows.Close()
			return err
		}
		labelByPost[postID] = append(labelByPost[postID], l)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	for i := range posts {
		posts[i].Targets = byPost[posts[i].ID]
		posts[i].Media = mediaByPost[posts[i].ID]
		posts[i].Labels = labelByPost[posts[i].ID]
	}
	return nil
}

// ---------------------------------------------------------------------------
// Status recomputation

// RecomputePostStatus derives posts.status from the post's target statuses
// and writes it. It must run inside the same transaction as every target
// status change so readers never see a stale aggregate.
//
// tx may be nil: the store's own transaction (if this Store is
// transaction-bound through WithTx) or the connection pool is used. The
// scheduler's claim/result code passes its own *sql.Tx.
//
// Rules, first match wins (TestPostStatusRecompute walks the table):
//  1. any target publishing            -> publishing
//  2. every target published           -> published
//  3. any target scheduled             -> scheduled, except a post that is
//     already queued or scheduled stays as set (outstanding work always
//     shows as scheduled, also while a retry waits out its backoff)
//  4. any published and any failed     -> partially_failed
//  5. every target pending             -> draft
//  6. every target canceled            -> canceled
//  7. every target failed              -> failed
//  8. any target canceled              -> canceled (the user canceled the
//     remainder of a partially published or failed post; rule 3 already
//     caught published+failed+canceled)
//  9. otherwise                        -> unchanged (mixes unreachable
//     through the public flows, e.g. published next to pending)
func (s *Store) RecomputePostStatus(ctx context.Context, tx *sql.Tx, postID int64) error {
	var r runner
	switch {
	case tx != nil:
		r = tx
	case s.tx != nil:
		r = s.tx
	default:
		r = s.db
	}
	var current string
	if err := r.QueryRowContext(ctx, `SELECT status FROM posts WHERE id = ?`, postID).Scan(&current); err != nil {
		return err
	}
	rows, err := r.QueryContext(ctx, `SELECT status FROM post_targets WHERE post_id = ?`, postID)
	if err != nil {
		return err
	}
	counts := map[domain.TargetStatus]int{}
	total := 0
	for rows.Next() {
		var st string
		if err := rows.Scan(&st); err != nil {
			_ = rows.Close()
			return err
		}
		counts[domain.TargetStatus(st)]++
		total++
	}
	if err := rows.Close(); err != nil {
		return err
	}
	st, keep := derivePostStatus(counts, total, domain.PostStatus(current))
	if keep {
		return nil
	}
	_, err = r.ExecContext(ctx, `UPDATE posts SET status = ?, updated_at = ? WHERE id = ?`,
		string(st), unix(nowUTC()), postID)
	return err
}

func derivePostStatus(c map[domain.TargetStatus]int, total int, current domain.PostStatus) (domain.PostStatus, bool) {
	// Review outcomes are terminal for the aggregate: a pending or rejected
	// post keeps that status even though its targets are scheduled (pending)
	// or pending again (rejected). Approval clears it before recomputing.
	if current == domain.PostPendingReview || current == domain.PostRejected {
		return "", true
	}
	if total == 0 {
		return "", true
	}
	if c[domain.TargetPublishing] > 0 {
		return domain.PostPublishing, false
	}
	if c[domain.TargetPublished] == total {
		return domain.PostPublished, false
	}
	if c[domain.TargetScheduled] > 0 {
		if current == domain.PostQueued || current == domain.PostScheduled {
			return "", true
		}
		return domain.PostScheduled, false
	}
	if c[domain.TargetPublished] > 0 && c[domain.TargetFailed] > 0 {
		return domain.PostPartiallyFailed, false
	}
	if c[domain.TargetPending] == total {
		return domain.PostDraft, false
	}
	if c[domain.TargetCanceled] == total {
		return domain.PostCanceled, false
	}
	if c[domain.TargetFailed] == total {
		return domain.PostFailed, false
	}
	if c[domain.TargetCanceled] > 0 {
		return domain.PostCanceled, false
	}
	return "", true
}
