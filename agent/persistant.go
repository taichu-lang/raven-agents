package agent

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/taichu-lang/raven-agents/agent/persistent"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"github.com/taichu-lang/raven-agents/pkg/database"
	"github.com/uptrace/bun"
)

type Repository interface {
	// AddTurn appends a new turn to the conversation, assigning it the next contiguous turn_seq
	// (1, 2, 3, ...), and returns the stored turn.
	AddTurn(
		ctx context.Context,
		turnContext *persistent.TurnContext,
		userMessageID string,
	) (*database.TurnModel, error)

	// UpdateTurn syncs the mutable turn state to the store and returns the updated turn.
	// annotations is the JSON array of the external web pages referenced in the turn.
	UpdateTurn(
		ctx context.Context,
		turnContext *persistent.TurnContext,
		annotations json.RawMessage,
	) (*database.TurnModel, error)

	// LoadLatestTurn returns the turn with the largest turn_seq of the conversation, or nil if none.
	LoadLatestTurn(ctx context.Context, conversationID string) (*database.TurnModel, error)

	// StoreMessages persists the messages produced by a single conversation turn. Scope carries the
	// conversation attributes that an underlying.Message does not know about.
	StoreMessages(
		ctx context.Context,
		turnContext *persistent.TurnContext,
		messages []*underlying.Message,
	) error

	LoadMessages(ctx context.Context, conversationID string) ([]*underlying.Message, error)

	// LoadMessagesAfter returns the messages stored after the given message id, used to rebuild the
	// compacted view from a summary's coverage anchor. An empty afterMessageID behaves like
	// LoadMessages.
	LoadMessagesAfter(
		ctx context.Context,
		conversationID string,
		afterMessageID string,
	) ([]*underlying.Message, error)

	// StoreSummary persists one compaction summary; the originals it covers stay untouched in the
	// messages table.
	StoreSummary(
		ctx context.Context,
		turnContext *persistent.TurnContext,
		summary *persistent.SummaryModel,
	) error

	// LoadLatestSummary returns the newest compaction summary of the conversation, or nil when none.
	LoadLatestSummary(ctx context.Context, conversationID string) (*persistent.SummaryModel, error)

	// Close releases the underlying database connections.
	Close() error
}

var _ Repository = (*persistent.StoreRef)(nil)
var _ Repository = (*persistent.DiscardStore)(nil)

func NewRepository(db *bun.DB, cfg *database.StoreConfig) (Repository, error) {
	if cfg == nil && db == nil {
		return &persistent.DiscardStore{}, nil
	}

	if db != nil {
		return persistent.NewStoreRef(db, slog.With("component", "persistent"), true), nil
	}

	if cfg.Postgres != nil {
		if p, err := database.NewPostgresStore(cfg.Postgres); err != nil {
			return nil, err
		} else {
			return persistent.NewStoreRef(p.DB(), p.Logger(), false), nil
		}
	}

	if s, err := database.NewSqliteStore(cfg.Sqlite); err != nil {
		return nil, err
	} else {
		return persistent.NewStoreRef(s.DB(), s.Logger(), false), nil
	}
}
