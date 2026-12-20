package polkit

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// promptingPolkit is a polkitd whose every action but org.test.yes takes a
// password, which nobody types until the test answers, or cancels.
type promptingPolkit struct {
	up        chan string // the cancellation id of a prompt put up
	answer    chan pkResult
	cancelled chan string
	plain     chan struct{} // if not nil, an answer to a plain question waits for it
	plainIn   chan struct{}
}

func (p *promptingPolkit) CheckAuthorization(_ pkSubject, action string, _ map[string]string,
	flags uint32, id string) (pkResult, *dbus.Error) {
	if action == "org.test.yes" {
		return pkResult{Authorized: true, Details: map[string]string{}}, nil
	}
	if flags&allowUserInter == 0 {
		if p.plain != nil {
			p.plainIn <- struct{}{}
			<-p.plain
		}
		return pkResult{Challenge: true, Details: map[string]string{}}, nil
	}
	p.up <- id
	return <-p.answer, nil
}

func (p *promptingPolkit) CancelCheckAuthorization(id string) *dbus.Error {
	p.cancelled <- id
	return nil
}

func prompting(t *testing.T) (*Checker, *promptingPolkit) {
	t.Helper()
	return promptingWith(t, nil)
}

func promptingWith(t *testing.T, plain chan struct{}) (*Checker, *promptingPolkit) {
	t.Helper()
	server, client := dbustest.Pair(t)
	pk := &promptingPolkit{up: make(chan string, 1000), answer: make(chan pkResult),
		cancelled: make(chan string, 1000), plainIn: make(chan struct{}, 1000), plain: plain}
	if err := server.Export(pk, authorityPath, authorityName+".Authority"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { close(pk.answer) })
	c := New(client)
	c.UID = func(s dbus.Sender) (uint32, error) {
		var uid uint32
		_, err := fmt.Sscanf(string(s), ":%d", &uid)
		return uid, err
	}
	return c, pk
}

func waitFor[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(20 * time.Second):
		t.Fatalf("%s: nothing for 20 s", what)
		panic("unreachable")
	}
}

const tooMany = "org.freedesktop.DBus.Error.LimitsExceeded"

// One user's calls cannot take up the bus's limit of waiting answers: past
// a few prompts they are refused at once, and other users' questions, with
// a prompt or without, go on being asked.
func TestPromptsPerUserAreLimited(t *testing.T) {
	c, pk := prompting(t)
	const calls = 400
	answers := make(chan *dbus.Error, calls)
	for range calls {
		go func() { answers <- c.Authorize(":1000", "org.test.x", nil, true) }()
	}
	for range calls - maxPromptsPerUID {
		if err := waitFor(t, "a call past the limit", answers); err == nil || err.Name != tooMany {
			t.Fatalf("a call past the limit: %v, want LimitsExceeded", err)
		}
	}
	ids := map[string]bool{}
	for range maxPromptsPerUID {
		ids[waitFor(t, "a prompt", pk.up)] = true
	}
	if len(ids) != maxPromptsPerUID || ids[""] {
		t.Errorf("%d prompts up, cancellation ids %v: want one each", maxPromptsPerUID, ids)
	}
	if err := c.Authorize(":1001", "org.test.x", nil, false); err == nil ||
		err.Name != "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired" {
		t.Errorf("another user without a prompt: %v", err)
	}
	// Nor is the user's own call that takes no password.
	if err := c.Authorize(":1000", "org.test.yes", nil, true); err != nil {
		t.Errorf("a call that needs no prompt: %v", err)
	}
	other := make(chan *dbus.Error, 1)
	go func() { other <- c.Authorize(":1001", "org.test.x", nil, true) }()
	waitFor(t, "another user's prompt", pk.up)
	for range maxPromptsPerUID + 1 {
		pk.answer <- pkResult{Authorized: true, Details: map[string]string{}}
	}
	if err := waitFor(t, "another user's answer", other); err != nil {
		t.Errorf("another user's prompt, answered: %v", err)
	}
	for range maxPromptsPerUID {
		if err := waitFor(t, "an answer", answers); err != nil {
			t.Errorf("a prompt answered: %v", err)
		}
	}
	noPromptsLeft(t, c)
}

func noPromptsLeft(t *testing.T, c *Checker) {
	t.Helper()
	for what, p := range map[string]*places{"prompts": &c.prompts, "questions": &c.asking} {
		p.mu.Lock()
		if p.all != 0 || len(p.byUID) != 0 {
			t.Errorf("%d %s still counted, by user %v", p.all, what, p.byUID)
		}
		p.mu.Unlock()
	}
}

// Many users together have a limit as well.
func TestPromptsOfAllUsersAreLimited(t *testing.T) {
	c, pk := prompting(t)
	answers := make(chan *dbus.Error, 100)
	for i := range maxPrompts {
		go func() { answers <- c.Authorize(dbus.Sender(fmt.Sprintf(":%d", 1000+i)), "org.test.x", nil, true) }()
	}
	for range maxPrompts {
		waitFor(t, "a prompt", pk.up)
	}
	if err := c.Authorize(":5000", "org.test.x", nil, true); err == nil || err.Name != tooMany {
		t.Errorf("one more user's prompt: %v, want LimitsExceeded", err)
	}
	if err := c.Authorize(":5000", "org.test.x", nil, false); err == nil || err.Name == tooMany {
		t.Errorf("one more user's plain question: %v", err)
	}
	for range maxPrompts { // dismissed
		pk.answer <- pkResult{Details: map[string]string{}}
		if err := waitFor(t, "an answer", answers); err == nil || err.Name != "org.freedesktop.DBus.Error.AccessDenied" {
			t.Errorf("a prompt dismissed: %v, want AccessDenied", err)
		}
	}
	noPromptsLeft(t, c)
}

// A prompt nobody answers is given up on and taken back, and its place is
// free again; so is that of one polkitd answers with an error, as it does
// when the caller has left the bus.
func TestPromptGivenUpOn(t *testing.T) {
	c, pk := prompting(t)
	c.Timeout = 300 * time.Millisecond
	for range 2 * maxPromptsPerUID {
		if _, _, err := c.Check(":1000", "org.test.x", nil, true); err == nil || errors.Is(err, ErrTooManyWaiting) {
			t.Fatalf("a prompt nobody answers: %v", err)
		}
		if up, got := waitFor(t, "a prompt", pk.up), waitFor(t, "a cancel", pk.cancelled); up == "" || up != got {
			t.Errorf("prompt %q, cancelled %q", up, got)
		}
	}
	noPromptsLeft(t, c)
}

func TestPromptPlaceFreeAfterAnError(t *testing.T) {
	server, client := dbustest.Pair(t)
	if err := server.ExportMethodTable(map[string]any{
		"CheckAuthorization": func(_ pkSubject, _ string, _ map[string]string, flags uint32, _ string) (pkResult, *dbus.Error) {
			if flags == 0 {
				return pkResult{Challenge: true, Details: map[string]string{}}, nil
			}
			return pkResult{}, dbus.NewError("org.freedesktop.PolicyKit1.Error.Failed", []any{"gone"})
		},
	}, authorityPath, authorityName+".Authority"); err != nil {
		t.Fatal(err)
	}
	c := New(client)
	c.UID = func(dbus.Sender) (uint32, error) { return 1000, nil }
	for range 2 * maxPromptsPerUID {
		if _, _, err := c.Check(":1.5", "org.test.x", nil, true); err == nil || errors.Is(err, ErrTooManyWaiting) {
			t.Fatalf("polkitd's error: %v", err)
		}
	}
	noPromptsLeft(t, c)
	c.UID = func(dbus.Sender) (uint32, error) { return 0, errors.New("no such name") }
	if _, _, err := c.Check(":1.5", "org.test.x", nil, true); err == nil {
		t.Error("a caller the bus does not know was asked about")
	}
	noPromptsLeft(t, c)
}

// Questions with no prompt wait for a turn and are not refused, however many
// users ask at once.
func TestPlainQuestionsWaitTheirTurn(t *testing.T) {
	plain := make(chan struct{})
	c, pk := promptingWith(t, plain)
	var wg sync.WaitGroup
	ask := func(from, n int) {
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, challenge, err := c.CheckUID(":1.5", uint32(from+i), "org.test.x", nil, false); err != nil || !challenge {
					t.Errorf("a plain question: challenge %v, %v", challenge, err)
				}
			}()
		}
	}
	ask(1000, maxPlain)
	for range maxPlain {
		waitFor(t, "a question", pk.plainIn)
	}
	// One more, which has not long to wait, does not reach polkitd.
	short := &Checker{Conn: c.Conn, Timeout: 200 * time.Millisecond, plain: c.plain}
	if _, _, err := short.polkitCheckUID(":1.5", 5000, "org.test.x", nil, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a question past the limit: %v, want that it waited", err)
	}
	if len(pk.plainIn) != 0 {
		t.Error("a question past the limit reached polkitd")
	}
	// Those that can wait are answered in turn.
	ask(2000, 2*maxPlain)
	close(plain)
	wg.Wait()
	if n := len(c.plain); n != 0 {
		t.Errorf("%d turns still taken", n)
	}
	noPromptsLeft(t, c)
}

// One user's questions cannot fill that queue either: past a few, those
// waiting for a turn among them, the next are refused at once.
func TestPlainQuestionsPerUserAreLimited(t *testing.T) {
	plain := make(chan struct{})
	c, pk := promptingWith(t, plain)
	var wg sync.WaitGroup
	flood := func(uid int) {
		for range maxPlainPerUID {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, _, err := c.CheckUID(":1.5", uint32(uid), "org.test.x", nil, false); err != nil {
					t.Errorf("a question of %d within the limit: %v", uid, err)
				}
			}()
		}
	}
	refused := func(uid int, what string) {
		t.Helper()
		answer := make(chan *dbus.Error, 1)
		go func() { answer <- c.Authorize(dbus.Sender(fmt.Sprintf(":%d", uid)), "org.test.x", nil, false) }()
		if err := waitFor(t, what, answer); err == nil || err.Name != tooMany {
			t.Errorf("%s: %v, want LimitsExceeded", what, err)
		}
	}
	flood(1000)
	for range maxPlainPerUID {
		waitFor(t, "a question", pk.plainIn)
	}
	refused(1000, "one more question of a user")
	flood(1001) // another user gets through, and now every turn is taken
	for range maxPlain - maxPlainPerUID {
		waitFor(t, "another user's question", pk.plainIn)
	}
	flood(1002)
	waiting := func() int {
		c.asking.mu.Lock()
		defer c.asking.mu.Unlock()
		return c.asking.byUID[1002]
	}
	for end := time.Now().Add(20 * time.Second); waiting() < maxPlainPerUID; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d of a third user's questions counted", waiting())
		}
	}
	refused(1002, "one more question of a user whose others all wait")
	close(plain)
	wg.Wait()
	noPromptsLeft(t, c)
}

// The bus daemon is asked for the caller's uid once for a question, and not
// at all when it is known.
func TestUIDAskedOnce(t *testing.T) {
	c, _ := prompting(t)
	lookups := 0
	uid := c.UID
	c.UID = func(s dbus.Sender) (uint32, error) { lookups++; return uid(s) }
	if ok, _, err := c.CheckUID(":1000", 1000, "org.test.yes", nil, true); !ok || err != nil || lookups != 0 {
		t.Errorf("CheckUID: %v, %v, %d lookups, want none", ok, err, lookups)
	}
	if err := c.Authorize(":1000", "org.test.yes", nil, true); err != nil || lookups != 1 {
		t.Errorf("Authorize: %v, %d lookups, want one", err, lookups)
	}
}

// A caller that has left the bus is not polkitd that has.
func TestCallerGoneIsNotPolkitdAbsent(t *testing.T) {
	c, _ := prompting(t)
	c.UID = func(dbus.Sender) (uint32, error) {
		return 0, dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner"}
	}
	if _, _, err := c.Check(":1.5", "org.test.x", nil, true); err == nil || Absent(err) {
		t.Errorf("caller gone: %v, read as polkitd absent: %v", err, Absent(err))
	}
}

// The wait for a turn and the answer to the question come out of one
// Timeout: the caller has given up by the time of a second. With one for
// each, a question that got its turn late ends a whole Timeout after that at
// the earliest, so a single try that ends sooner is proof; a busy machine
// gets more tries, with more time.
func TestTurnAndAnswerShareOneTimeout(t *testing.T) {
	plain := make(chan struct{})
	defer close(plain)
	c, pk := promptingWith(t, plain) // polkitd answers nothing
	for range maxPlain {
		c.plain <- struct{}{}
	}
	var took []string
	for timeout := 200 * time.Millisecond; timeout < 20*time.Second; timeout *= 2 {
		c.Timeout = timeout
		ended := make(chan time.Time, 1)
		go func() {
			if _, _, err := c.CheckUID(":1.5", 1000, "org.test.x", nil, false); err == nil || Absent(err) {
				t.Errorf("a question polkitd does not answer: %v", err)
			}
			ended <- time.Now()
		}()
		time.Sleep(timeout / 2) // it waits for its turn
		turn := time.Now()
		<-c.plain
		end := waitFor(t, "the end of the question", ended)
		c.plain <- struct{}{}
		select {
		case <-pk.plainIn: // it had its turn, and was asked
			if end.Before(turn.Add(timeout)) {
				return
			}
		default:
		}
		took = append(took, fmt.Sprintf("%v after its turn, of %v", end.Sub(turn), timeout))
	}
	t.Errorf("no question ended within its Timeout: %v", took)
}

// The prompt has a Timeout of its own, whatever the plain question took of
// its: a person would see it go as soon as it came up. Only a lower bound on
// the time, which a loaded machine does not break.
func TestPromptHasItsOwnTimeout(t *testing.T) {
	plain := make(chan struct{})
	c, pk := promptingWith(t, plain)
	c.Timeout = 3 * time.Second
	ended := make(chan error, 1)
	go func() {
		_, _, err := c.CheckUID(":1.5", 1000, "org.test.x", nil, true)
		ended <- err
	}()
	waitFor(t, "the plain question", pk.plainIn)
	time.Sleep(c.Timeout / 4)
	answered := time.Now()
	close(plain)
	up := waitFor(t, "the prompt", pk.up)
	if got := waitFor(t, "its cancel", pk.cancelled); got != up {
		t.Errorf("cancelled %q, up %q", got, up)
	}
	if d := time.Since(answered); d < c.Timeout {
		t.Errorf("the prompt had %v, want %v", d, c.Timeout)
	}
	if err := waitFor(t, "the end", ended); err == nil || Absent(err) {
		t.Errorf("the call ended with %v, want a refusal", err)
	}
	noPromptsLeft(t, c)
}
