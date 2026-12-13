package infrastructure

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/taichu-lang/raven-agents/pkg/database"
	"github.com/uptrace/bun"
)

type MediaSource string

const (
	MediaSourceUploaded  MediaSource = "uploaded"
	MediaSourceGenerated MediaSource = "generated"

	// MediaSourceMask is a mask of an image edit; it is referenced by its message only, never listed in the
	// library.
	MediaSourceMask MediaSource = "mask"
)

// MediaModel maps one media of the media library onto the `media` table. Keep it in sync with
// migrations/postgres/06_media.up.sql and migrations/sqlite/06_media.up.sql.
type MediaModel struct {
	bun.BaseModel `bun:"table:media,alias:md"`

	ID int64 `bun:"id,pk,autoincrement"`

	// MediaID is the public identifier, the one referenced by messages (raven-file://<media_id>).
	MediaID string `bun:"media_id,notnull,unique"`

	// UserID is the owner; a media is only visible to its owner.
	UserID    int64       `bun:"user_id,notnull"`
	Source    MediaSource `bun:"source,notnull"`
	MediaType string      `bun:"media_type,notnull"`
	Size      int64       `bun:"size,notnull"`
	Width     int         `bun:"width,notnull"`
	Height    int         `bun:"height,notnull"`

	// ObjectKey locates the bytes in the object store.
	ObjectKey string `bun:"object_key,notnull"`

	// SHA256 is the hex digest of the bytes; an upload matching a live media of the same user reuses it.
	SHA256 string `bun:"sha256,notnull"`

	// Name is the file name of an uploaded media, empty for a generated one.
	Name string `bun:"name,notnull"`

	// Prompt is the prompt of a generated media.
	Prompt string `bun:"prompt,notnull"`

	OriginConversationID string `bun:"origin_conversation_id,notnull"`
	OriginMessageID      string `bun:"origin_message_id,notnull"`

	// CreatedAt and DeletedAt are unix timestamps in seconds; DeletedAt is 0 while the media is live.
	CreatedAt int64 `bun:"created_at,notnull"`
	DeletedAt int64 `bun:"deleted_at,notnull"`
}

type MediaStore struct {
	db     *bun.DB
	logger *slog.Logger
}

func NewMediaStore(db *bun.DB, logger *slog.Logger) *MediaStore {
	return &MediaStore{db: db, logger: logger}
}

func (s *MediaStore) Create(ctx context.Context, media *MediaModel) error {
	if media.CreatedAt == 0 {
		media.CreatedAt = time.Now().Unix()
	}

	if _, err := s.db.NewInsert().Model(media).Exec(ctx); err != nil {
		return fmt.Errorf("create media %q: %w", media.MediaID, err)
	}

	return nil
}

// Get returns the live media of the user, or nil when there is none.
func (s *MediaStore) Get(ctx context.Context, userID int64, mediaID string) (*MediaModel, error) {
	return s.first(ctx, s.db.NewSelect().
		Where("media_id = ?", mediaID).
		Where("user_id = ?", userID).
		Where("deleted_at = 0"))
}

// GetByID returns the live media whatever its owner, or nil; the caller has authorized the access otherwise
// (ex: a signed url).
func (s *MediaStore) GetByID(ctx context.Context, mediaID string) (*MediaModel, error) {
	return s.first(ctx, s.db.NewSelect().
		Where("media_id = ?", mediaID).
		Where("deleted_at = 0"))
}

// FindBySHA256 returns the live media of the user with the digest, or nil.
func (s *MediaStore) FindBySHA256(ctx context.Context, userID int64, digest string) (*MediaModel, error) {
	return s.first(ctx, s.db.NewSelect().
		Where("user_id = ?", userID).
		Where("sha256 = ?", digest).
		Where("deleted_at = 0").
		Order("id DESC").
		Limit(1))
}

// List returns one cursor page of the user's live media, newest first. from is the id of the last item of the
// previous page, zero starts from the newest; an empty source lists every source but the masks, empty media
// types every media type.
func (s *MediaStore) List(
	ctx context.Context,
	userID int64,
	source MediaSource,
	mediaTypes []string,
	from, limit int64,
) ([]*MediaModel, error) {
	items := make([]*MediaModel, 0)
	query := s.db.NewSelect().
		Model(&items).
		Where("user_id = ?", userID).
		Where("deleted_at = 0").
		Order("id DESC").
		Limit(limit)
	if source != "" {
		query = query.Where("source = ?", source)
	} else {
		query = query.Where("source != ?", MediaSourceMask)
	}

	if len(mediaTypes) > 0 {
		query = query.Where("media_type IN (?)", bun.List(mediaTypes))
	}

	if from > 0 {
		query = query.Where("id < ?", from)
	}

	if err := query.Scan(ctx); err != nil {
		return nil, fmt.Errorf("list media of user %d: %w", userID, err)
	}

	return items, nil
}

// Delete soft deletes the media of the user; it reports false when there was no live media to delete.
func (s *MediaStore) Delete(ctx context.Context, userID int64, mediaID string) (bool, error) {
	result, err := s.db.NewUpdate().
		Model((*MediaModel)(nil)).
		Set("deleted_at = ?", time.Now().Unix()).
		Where("media_id = ?", mediaID).
		Where("user_id = ?", userID).
		Where("deleted_at = 0").
		Exec(ctx)
	if err != nil {
		return false, fmt.Errorf("delete media %q: %w", mediaID, err)
	}

	count, err := result.RowsAffected()
	return count > 0, err
}

func (s *MediaStore) first(ctx context.Context, query *bun.SelectQuery) (*MediaModel, error) {
	media := new(MediaModel)
	if err := query.Model(media).Limit(1).Scan(ctx); err != nil {
		if database.IsNoRows(err) {
			return nil, nil
		}

		return nil, fmt.Errorf("get media: %w", err)
	}

	return media, nil
}
