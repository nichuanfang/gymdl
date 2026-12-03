package bot

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/aichat"
	tb "gopkg.in/telebot.v4"
)

type aiAcknowledgedContext struct {
	*maintTestContext
	ack chan struct{}
}

func (c *aiAcknowledgedContext) Args() []string { return []string{"more", "batch"} }
func (c *aiAcknowledgedContext) Respond(...*tb.CallbackResponse) error {
	close(c.ack)
	return nil
}

func TestAIRefreshAcknowledgesBeforeWaitingForActiveTurn(t *testing.T) {
	api, calls := maintTestBot(t)
	store, err := aichat.OpenStore(filepath.Join(t.TempDir(), "chat.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app := &BotApp{aiStore: store, cfg: &config.Config{AI: &config.AIConfig{Enable: true}}}
	unblock := app.aiTurnLock(7)
	defer unblock()
	c := &aiAcknowledgedContext{maintTestContext: maintContext(api, 7), ack: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- app.HandleAICandidateCallback(c) }()
	select {
	case <-c.ack:
	case <-time.After(time.Second):
		t.Fatal("refresh waited for the active turn before acknowledging")
	}
	maintWait(t, calls, "sendMessage", func(call maintCall) bool { return strings.Contains(call.text, "已排队") })
	unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("refresh did not leave the queue")
	}
}

func TestAITurnQueueClearCancelsOnlyItsUserAndOrdersNewTurns(t *testing.T) {
	app := &BotApp{}
	first, _, releaseFirst, _ := app.enqueueAITurn(t.Context(), 7, 9, false)
	defer releaseFirst()
	queued, _, releaseQueued, _ := app.enqueueAITurn(t.Context(), 7, 9, false)
	defer releaseQueued()
	other, otherReady, releaseOther, _ := app.enqueueAITurn(t.Context(), 8, 9, false)
	defer releaseOther()
	clear, clearReady, releaseClear, _ := app.enqueueAITurn(t.Context(), 7, 9, true)
	defer releaseClear()
	fresh, freshReady, releaseFresh, _ := app.enqueueAITurn(t.Context(), 7, 9, false)
	defer releaseFresh()
	if first.Err() != context.Canceled || queued.Err() != context.Canceled || other.Err() != nil || clear.Err() != nil || fresh.Err() != nil {
		t.Fatal("clear must cancel earlier turns of its user only")
	}
	assertWaiting := func(ready <-chan struct{}) {
		t.Helper()
		select {
		case <-ready:
			t.Fatal("queued turn ran before its predecessor")
		default:
		}
	}
	releaseQueued()
	assertWaiting(otherReady)
	releaseFirst()
	select {
	case <-otherReady:
	default:
		t.Fatal("next live turn was not released")
	}
	assertWaiting(clearReady)
	releaseOther()
	select {
	case <-clearReady:
	default:
		t.Fatal("clear barrier was not released")
	}
	assertWaiting(freshReady)
	releaseClear()
	select {
	case <-freshReady:
	default:
		t.Fatal("new turn remained blocked after clear")
	}
	releaseFresh()
	if len(app.aiTurnLocks) != 0 {
		t.Fatal("queue entries leaked")
	}
}

// TestAITurnLockSerialisesSameChat pins the fix for two quick messages running
// overlapping LLM turns and both writing the same history rows.
func TestAITurnLockSerialisesSameChat(t *testing.T) {
	app := &BotApp{aiTurnLocks: make(map[int64]*aiTurnLockEntry)}
	var inFlight, maxInFlight int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := app.aiTurnLock(7)
			defer unlock()
			mu.Lock()
			inFlight++
			if inFlight > maxInFlight {
				maxInFlight = inFlight
			}
			mu.Unlock()
			time.Sleep(10 * time.Millisecond)
			mu.Lock()
			inFlight--
			mu.Unlock()
		}()
	}
	wg.Wait()
	if maxInFlight != 1 {
		t.Fatalf("%d turns ran at once for one chat", maxInFlight)
	}
	app.aiTurnMu.Lock()
	leaked := len(app.aiTurnLocks)
	app.aiTurnMu.Unlock()
	if leaked != 0 {
		t.Fatalf("lock map leaked %d entries", leaked)
	}
}

// TestAITurnLockAllowsDifferentChats keeps the lock per-chat: one slow user must
// not block another user's conversation.
func TestAITurnLockAllowsDifferentChats(t *testing.T) {
	app := &BotApp{aiTurnLocks: make(map[int64]*aiTurnLockEntry)}
	first := app.aiTurnLock(1)
	defer first()
	done := make(chan struct{})
	go func() {
		unlock := app.aiTurnLock(2)
		unlock()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a second chat waited on the first chat's lock")
	}
}

func TestAITurnLockKeepsEntryWhileQueuedTurnsExist(t *testing.T) {
	app := &BotApp{aiTurnLocks: make(map[int64]*aiTurnLockEntry)}
	firstUnlock := app.aiTurnLock(9)
	secondAcquired := make(chan struct{})
	secondRelease := make(chan struct{})
	go func() {
		unlock := app.aiTurnLock(9)
		close(secondAcquired)
		<-secondRelease
		unlock()
	}()
	waitForAITurnLockRefs(t, app, 9, 2)
	firstUnlock()
	select {
	case <-secondAcquired:
	case <-time.After(time.Second):
		t.Fatal("second turn did not acquire the chat lock")
	}

	thirdAcquired := make(chan struct{})
	thirdRelease := make(chan struct{})
	go func() {
		unlock := app.aiTurnLock(9)
		close(thirdAcquired)
		<-thirdRelease
		unlock()
	}()
	waitForAITurnLockRefs(t, app, 9, 2)
	app.aiTurnMu.Lock()
	entry := app.aiTurnLocks[9]
	app.aiTurnMu.Unlock()
	if entry == nil {
		t.Fatal("queued turns lost their shared lock entry")
	}
	close(secondRelease)
	select {
	case <-thirdAcquired:
	case <-time.After(time.Second):
		t.Fatal("third turn did not acquire the shared chat lock")
	}
	close(thirdRelease)
	waitForAITurnLockRefs(t, app, 9, 0)
	app.aiTurnMu.Lock()
	defer app.aiTurnMu.Unlock()
	if len(app.aiTurnLocks) != 0 {
		t.Fatalf("lock map leaked %d entries", len(app.aiTurnLocks))
	}
}

func waitForAITurnLockRefs(t *testing.T, app *BotApp, chatID int64, want int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		app.aiTurnMu.Lock()
		entry := app.aiTurnLocks[chatID]
		refs := 0
		if entry != nil {
			refs = entry.refs
		}
		app.aiTurnMu.Unlock()
		if refs == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("lock references for chat %d did not become %d", chatID, want)
}
