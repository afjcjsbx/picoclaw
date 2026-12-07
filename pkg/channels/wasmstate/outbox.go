package wasmstate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// SendStatus describes what the host knows about delivery of an operation.
type SendStatus string

const (
	// SendUnknown means a request may have been delivered without a receipt.
	SendUnknown SendStatus = "unknown"
	// SendSent means the provider confirmed delivery.
	SendSent SendStatus = "sent"
	// SendRejected means the operation failed and is terminal for this ID.
	SendRejected SendStatus = "rejected"
	// SendRetryable is safe only when the provider definitely did not deliver.
	SendRetryable SendStatus = "retryable"
)

// SendResult persists a classification and observed provider message IDs.
// It carries no request payload, tokens or provider error text.
type SendResult struct {
	Status     SendStatus
	MessageIDs []string
}

// ErrSendFinished indicates that an attempt cannot change its recorded result.
var ErrSendFinished = errors.New("delivery state send attempt is already finished or superseded")

// SendAttempt identifies the single caller authorized to perform and complete
// an outgoing operation. Call Finish once the delivery outcome is known.
type SendAttempt struct {
	store      *Store
	id         string
	generation int64
}

// BeginSend records an unknown outcome before any network I/O. Only a caller
// receiving a non-nil attempt may issue the request. Existing unknown, sent
// and terminally rejected operations return their result without an attempt.
// Reuse the same stable operation ID when obtaining or retrying a result.
func (s *Store) BeginSend(ctx context.Context, operationID string) (*SendAttempt, SendResult, error) {
	if strings.TrimSpace(operationID) == "" {
		return nil, SendResult{}, errors.New("a send operation requires a stable ID")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, SendResult{}, err
	}
	defer tx.Rollback()
	var generation int64
	err = tx.QueryRowContext(ctx, `INSERT INTO outbox (id, attempt, status, finished) VALUES (?, 1, 'unknown', 0)
		ON CONFLICT(id) DO UPDATE SET attempt = outbox.attempt + 1, status = 'unknown', message_ids = NULL, finished = 0
		WHERE outbox.status = 'retryable' RETURNING attempt`, operationID).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		var result SendResult
		var ids []byte
		if scanErr := tx.QueryRowContext(ctx, "SELECT status, message_ids FROM outbox WHERE id = ?", operationID).
			Scan(&result.Status, &ids); scanErr != nil {
			return nil, SendResult{}, scanErr
		}
		if len(ids) != 0 {
			if decodeErr := json.Unmarshal(ids, &result.MessageIDs); decodeErr != nil {
				return nil, SendResult{}, decodeErr
			}
		}
		return nil, result, nil
	}
	if err != nil {
		return nil, SendResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return nil, SendResult{}, err
	}
	return &SendAttempt{store: s, id: operationID, generation: generation}, SendResult{Status: SendUnknown}, nil
}

// Finish records the outcome of this attempt. If completion cannot be saved,
// the durable unknown reservation still prevents an unsafe retransmission.
func (a *SendAttempt) Finish(ctx context.Context, result SendResult) error {
	var ids []byte
	switch result.Status {
	case SendSent:
		if len(result.MessageIDs) != 0 {
			var err error
			ids, err = json.Marshal(result.MessageIDs)
			if err != nil {
				return err
			}
		}
	case SendUnknown, SendRejected, SendRetryable:
		if len(result.MessageIDs) != 0 {
			return errors.New("only a confirmed send may record provider message IDs")
		}
	default:
		return errors.New("invalid send outcome")
	}
	update, err := a.store.db.ExecContext(ctx, `UPDATE outbox SET status = ?, message_ids = ?, finished = 1
		WHERE id = ? AND attempt = ? AND status = 'unknown' AND finished = 0`, result.Status, ids, a.id, a.generation)
	if err != nil {
		return err
	}
	count, err := update.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrSendFinished
	}
	return nil
}
