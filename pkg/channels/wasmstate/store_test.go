package wasmstate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	fixtureChannel = "fixture-channel"
	fixtureAccount = "fixture-account"
	fixtureChat    = "fixture-chat"
	privateReply   = "synthetic-private-context"
)

func openFixture(t *testing.T, home, account string) *Store {
	t.Helper()
	store, err := Open(t.Context(), home, fixtureChannel, account)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func pollMessage(id, chat, body, reply string) PollMessage {
	return PollMessage{
		InboxMessage: InboxMessage{ID: id, ChatID: chat, Payload: []byte(body)},
		ReplyContext: []byte(reply),
	}
}

func requireCursor(t *testing.T, store *Store, value string) Cursor {
	t.Helper()
	cursor, err := store.Cursor(t.Context())
	require.NoError(t, err)
	require.Equal(t, value, cursor.Value)
	return cursor
}

func requirePending(t *testing.T, store *Store, ids ...string) []InboxMessage {
	t.Helper()
	pending, err := store.Pending(t.Context(), 100)
	require.NoError(t, err)
	require.Len(t, pending, len(ids))
	for i, id := range ids {
		require.Equal(t, id, pending[i].ID)
	}
	return pending
}

func requireReply(t *testing.T, store *Store, chat, id, expected string) {
	t.Helper()
	reply, err := store.ReplyContext(t.Context(), chat, id)
	require.NoError(t, err)
	require.Equal(t, expected, string(reply))
}

func TestInboxCommitAcknowledgeAndDeduplicateAcrossReopen(t *testing.T) {
	home := t.TempDir()
	store := openFixture(t, home, fixtureAccount)
	reader := openFixture(t, home, fixtureAccount)
	first := requireCursor(t, store, "")
	stale := requireCursor(t, reader, "")
	require.NoError(t, store.CommitPoll(t.Context(), first, "page-1", []PollMessage{
		pollMessage("1", fixtureChat, "fixture body", privateReply),
		pollMessage("2", fixtureChat, "another fixture body", "newer fixture context"),
		pollMessage("1", fixtureChat, "replayed body", "replayed context"),
	}))
	page := requirePending(t, reader, "1", "2")
	require.Equal(t, "fixture body", string(page[0].Payload))
	encoded, err := json.Marshal(page)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "ReplyContext")
	requireReply(t, store, fixtureChat, "1", privateReply)
	requireReply(t, store, fixtureChat, "", "newer fixture context")
	requireReply(t, store, "other-chat", "1", "")
	require.ErrorIs(t, reader.CommitPoll(t.Context(), stale, "stale", []PollMessage{
		pollMessage("3", fixtureChat, "must remain uncommitted", privateReply),
	}), ErrStaleCursor)
	require.NoError(t, reader.Ack(t.Context(), "1"))
	require.NoError(t, reader.Ack(t.Context(), "1"))
	require.ErrorIs(t, reader.Ack(t.Context(), "missing"), ErrUnknownMessage)
	var removedBody []byte
	require.NoError(t, reader.db.QueryRow("SELECT payload FROM inbox WHERE id = '1'").Scan(&removedBody))
	require.Nil(t, removedBody)
	require.NoError(t, store.Close())
	require.NoError(t, reader.Close())

	reopened := openFixture(t, home, fixtureAccount)
	previous := requireCursor(t, reopened, "page-1")
	requireReply(t, reopened, fixtureChat, "1", privateReply)
	require.NoError(t, reopened.CommitPoll(t.Context(), previous, "page-2", []PollMessage{
		pollMessage("1", fixtureChat, "replayed after reopen", "must not replace"),
	}))
	requirePending(t, reopened, "2")
	requireReply(t, reopened, fixtureChat, "1", privateReply)
	requireCursor(t, reopened, "page-2")
}

func TestPollRollbackAndAccountIsolation(t *testing.T) {
	home := t.TempDir()
	first := openFixture(t, home, "fixture-account/first")
	second := openFixture(t, home, "fixture-account/second")
	initial := requireCursor(t, first, "")
	err := first.CommitPoll(t.Context(), initial, "invalid-page", []PollMessage{
		pollMessage("same-id", fixtureChat, "valid message", privateReply),
		pollMessage("same-id", "other-chat", "ID collision", "other fixture context"),
	})
	require.ErrorContains(t, err, "different chat")
	requirePending(t, first)
	requireReply(t, first, fixtureChat, "", "")
	require.Equal(t, initial, requireCursor(t, first, ""))
	require.ErrorIs(t, second.CommitPoll(t.Context(), initial, "wrong-account", nil), ErrStaleCursor)
	for _, store := range []*Store{first, second} {
		require.NoError(t, store.CommitPoll(t.Context(), requireCursor(t, store, ""), "valid-page", []PollMessage{
			pollMessage("same-id", fixtureChat, "per-account inbox", privateReply),
		}))
	}
	require.NoError(t, first.Ack(t.Context(), "same-id"))
	requirePending(t, first)
	requirePending(t, second, "same-id")
}

func TestSeedNativeIsOneTimeAndUsesOnlyPrivateReplyLookup(t *testing.T) {
	home := t.TempDir()
	store := openFixture(t, home, fixtureAccount)
	err := store.SeedNative(t.Context(), "invalid-seed", map[string]string{"": privateReply})
	require.Error(t, err)
	requireCursor(t, store, "")
	require.NoError(t, store.SeedNative(t.Context(), "legacy-page", map[string]string{fixtureChat: privateReply}))
	requirePending(t, store)
	requireReply(t, store, fixtureChat, "", privateReply)
	requireReply(t, store, fixtureChat, "unknown-message", "")
	require.NoError(t, store.Close())
	store = openFixture(t, home, fixtureAccount)
	require.NoError(
		t,
		store.SeedNative(t.Context(), "must-not-overwrite", map[string]string{fixtureChat: "other context"}),
	)
	seeded := requireCursor(t, store, "legacy-page")
	requireReply(t, store, fixtureChat, "", privateReply)
	require.NoError(t, store.CommitPoll(t.Context(), seeded, "wasm-page", []PollMessage{
		pollMessage("new", fixtureChat, "fixture body", "new private context"),
	}))
	require.NoError(t, store.SeedNative(t.Context(), "stale-import", nil))
	requireCursor(t, store, "wasm-page")
	requireReply(t, store, fixtureChat, "", "new private context")

	usedForSending := openFixture(t, home, "fixture-send-first")
	attempt, _, err := usedForSending.BeginSend(t.Context(), "fixture-send")
	require.NoError(t, err)
	require.NotNil(t, attempt)
	require.NoError(
		t,
		usedForSending.SeedNative(t.Context(), "must-not-seed", map[string]string{fixtureChat: privateReply}),
	)
	requireCursor(t, usedForSending, "")
	requireReply(t, usedForSending, fixtureChat, "", "")
}

func TestStateSurvivesAbruptProcessExit(t *testing.T) {
	for _, scenario := range []string{"before-commit", "after-commit", "after-ack", "send-without-receipt"} {
		t.Run(scenario, func(t *testing.T) {
			home := t.TempDir()
			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDeliveryStateCrashChild$")
			child.Env = append(
				os.Environ(),
				"PICOCLAW_WASMSTATE_CHILD_HOME="+home,
				"PICOCLAW_WASMSTATE_CHILD_SCENARIO="+scenario,
			)
			output, err := child.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 24 {
				t.Fatalf("fixture did not reach simulated crash: %v\n%s", err, output)
			}
			store := openFixture(t, home, fixtureAccount)
			switch scenario {
			case "before-commit":
				requireCursor(t, store, "")
				requirePending(t, store)
				requireReply(t, store, fixtureChat, "", "")
			case "after-commit":
				requireCursor(t, store, "committed-page")
				requirePending(t, store, "1")
				requireReply(t, store, fixtureChat, "1", privateReply)
			case "after-ack":
				requireCursor(t, store, "committed-page")
				requirePending(t, store)
				requireReply(t, store, fixtureChat, "1", privateReply)
			case "send-without-receipt":
				attempt, result, err := store.BeginSend(t.Context(), "fixture-operation")
				require.NoError(t, err)
				require.Nil(t, attempt)
				require.Equal(t, SendResult{Status: SendUnknown}, result)
			}
		})
	}
}

func TestDeliveryStateCrashChild(t *testing.T) {
	home := os.Getenv("PICOCLAW_WASMSTATE_CHILD_HOME")
	if home == "" {
		return
	}
	store := openFixture(t, home, fixtureAccount)
	cursor := requireCursor(t, store, "")
	batch := []PollMessage{pollMessage("1", fixtureChat, "fixture body", privateReply)}
	ctx := context.Background()
	switch os.Getenv("PICOCLAW_WASMSTATE_CHILD_SCENARIO") {
	case "before-commit":
		tx, err := store.db.BeginTx(ctx, nil)
		require.NoError(t, err)
		require.NoError(t, applyPoll(ctx, tx, cursor, "committed-page", batch))
	case "after-commit":
		require.NoError(t, store.CommitPoll(ctx, cursor, "committed-page", batch))
	case "after-ack":
		require.NoError(t, store.CommitPoll(ctx, cursor, "committed-page", batch))
		require.NoError(t, store.Ack(ctx, "1"))
	case "send-without-receipt":
		attempt, _, err := store.BeginSend(ctx, "fixture-operation")
		require.NoError(t, err)
		require.NotNil(t, attempt)
	default:
		t.Fatal("unknown crash fixture")
	}
	// Bypass rollbacks, database Close and all test cleanup in this process.
	os.Exit(24)
}

func TestSendAttemptAllowsRetryOnlyAfterKnownNonDelivery(t *testing.T) {
	home := t.TempDir()
	store := openFixture(t, home, fixtureAccount)
	other := openFixture(t, home, fixtureAccount)
	attempt, initial, err := store.BeginSend(t.Context(), "operation")
	require.NoError(t, err)
	require.NotNil(t, attempt)
	require.Equal(t, SendUnknown, initial.Status)
	duplicate, observed, err := other.BeginSend(t.Context(), "operation")
	require.NoError(t, err)
	require.Nil(t, duplicate)
	require.Equal(t, initial, observed)

	require.NoError(t, attempt.Finish(t.Context(), SendResult{Status: SendRetryable}))
	retry, _, err := other.BeginSend(t.Context(), "operation")
	require.NoError(t, err)
	require.NotNil(t, retry)
	require.ErrorIs(t, attempt.Finish(t.Context(), SendResult{Status: SendUnknown}), ErrSendFinished)
	delivered := SendResult{Status: SendSent, MessageIDs: []string{"observed-id"}}
	require.NoError(t, retry.Finish(t.Context(), delivered))
	require.NoError(t, other.Close())
	reopened := openFixture(t, home, fixtureAccount)
	duplicate, observed, err = reopened.BeginSend(t.Context(), "operation")
	require.NoError(t, err)
	require.Nil(t, duplicate)
	require.Equal(t, delivered, observed)

	for _, terminal := range []SendStatus{SendUnknown, SendRejected} {
		id := string(terminal)
		attempt, _, err := reopened.BeginSend(t.Context(), id)
		require.NoError(t, err)
		require.NotNil(t, attempt)
		require.NoError(t, attempt.Finish(t.Context(), SendResult{Status: terminal}))
		require.ErrorIs(t, attempt.Finish(t.Context(), SendResult{Status: SendRetryable}), ErrSendFinished)
		duplicate, observed, err := store.BeginSend(t.Context(), id)
		require.NoError(t, err)
		require.Nil(t, duplicate)
		require.Equal(t, terminal, observed.Status)
	}
}

func TestConcurrentSendReservationHasOneWinner(t *testing.T) {
	home := t.TempDir()
	first := openFixture(t, home, fixtureAccount)
	second := openFixture(t, home, fixtureAccount)
	type result struct {
		attempt *SendAttempt
		state   SendResult
		err     error
	}
	const callers = 8
	results := make(chan result, callers)
	start := make(chan struct{})
	var workers sync.WaitGroup
	for i := range callers {
		store := first
		if i%2 != 0 {
			store = second
		}
		workers.Go(func() {
			<-start
			attempt, state, err := store.BeginSend(t.Context(), "shared-operation")
			results <- result{attempt, state, err}
		})
	}
	close(start)
	workers.Wait()
	close(results)
	winners := 0
	for attempt := range results {
		require.NoError(t, attempt.err)
		require.Equal(t, SendUnknown, attempt.state.Status)
		if attempt.attempt != nil {
			winners++
		}
	}
	require.Equal(t, 1, winners)
}

func TestStateRejectsAnUnprotectedExistingDirectory(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, stateDirectory)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.Chmod(dir, 0o755))
	store, err := Open(t.Context(), home, fixtureChannel, fixtureAccount)
	if store != nil {
		_ = store.Close()
	}
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "owner"), err.Error())
}

func TestPollLeaseExcludesAnotherProcessAndSurvivesRestart(t *testing.T) {
	home := t.TempDir()
	release, err := LockPoll(home, fixtureChannel, fixtureAccount)
	require.NoError(t, err)
	runChild := func(wantLocked bool) {
		t.Helper()
		command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPollLeaseChild$")
		command.Env = append(os.Environ(), "PICOCLAW_WASMSTATE_LOCK_HOME="+home)
		if wantLocked {
			command.Env = append(command.Env, "PICOCLAW_WASMSTATE_EXPECT_LOCK=1")
		}
		output, err := command.CombinedOutput()
		require.NoError(t, err, "%s", output)
	}
	runChild(true)
	release()
	runChild(false)
}

func TestPollLeaseChild(t *testing.T) {
	home := os.Getenv("PICOCLAW_WASMSTATE_LOCK_HOME")
	if home == "" {
		t.Skip("poll lease child process")
	}
	release, err := LockPoll(home, fixtureChannel, fixtureAccount)
	if release != nil {
		defer release()
	}
	if os.Getenv("PICOCLAW_WASMSTATE_EXPECT_LOCK") == "1" {
		require.Error(t, err)
		return
	}
	require.NoError(t, err)
}
