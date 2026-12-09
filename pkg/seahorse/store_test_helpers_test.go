package seahorse

import "context"

// The helpers in this file preserve the small storage-fixture surface that
// seahorse tests used before the unused production Store methods were removed.
// They deliberately live in a _test.go file so the production package does not
// expose test-only APIs.

func (s *Store) AddMessageWithParts(
	ctx context.Context,
	convID int64,
	role string,
	parts []MessagePart,
	tokenCount int,
) (*Message, error) {
	ids, err := s.AddMessagesBatch(ctx, convID, []Message{{
		Role:       role,
		TokenCount: tokenCount,
		Parts:      parts,
	}})
	if err != nil {
		return nil, err
	}
	return s.GetMessageByID(ctx, ids[0])
}

func (s *Store) UpsertContextItems(ctx context.Context, convID int64, items []ContextItem) error {
	return retryBusy(ctx, func() error {
		return s.upsertContextItemsOnceTest(ctx, convID, items)
	})
}

func (s *Store) upsertContextItemsOnceTest(ctx context.Context, convID int64, items []ContextItem) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, "DELETE FROM context_items WHERE conversation_id = ?", convID); err != nil {
		return err
	}

	for _, item := range items {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO context_items (conversation_id, ordinal, item_type, summary_id, message_id, token_count)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			convID,
			item.Ordinal,
			item.ItemType,
			nullString(item.SummaryID),
			nullInt64(item.MessageID),
			item.TokenCount,
		); err != nil {
			return err
		}
	}
	if err := bumpConversationVersionTx(ctx, tx, convID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ClearContextItems(ctx context.Context, convID int64) error {
	return retryBusy(ctx, func() error {
		return s.clearContextItemsOnceTest(ctx, convID)
	})
}

func (s *Store) clearContextItemsOnceTest(ctx context.Context, convID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM context_items WHERE conversation_id = ?", convID); err != nil {
		return err
	}
	if err := bumpConversationVersionTx(ctx, tx, convID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) AppendContextMessages(ctx context.Context, convID int64, messageIDs []int64) error {
	items := make([]ContextItem, len(messageIDs))
	for i, id := range messageIDs {
		items[i] = ContextItem{ItemType: "message", MessageID: id}
	}
	return s.appendContextItems(ctx, convID, items)
}

func (s *Store) LinkSummaryToMessages(
	ctx context.Context,
	summaryID string,
	messageIDs []int64,
) error {
	return retryBusy(ctx, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := linkSummaryToMessagesTx(ctx, tx, summaryID, messageIDs); err != nil {
			return err
		}
		return tx.Commit()
	})
}
