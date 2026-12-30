package push_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"sucrose/internal/alarm"
	"sucrose/internal/auth"
	"sucrose/internal/guard"
	"sucrose/internal/push"
	"sucrose/internal/store"
)

const (
	phoneToken  = "phone-0123456789abcdef"
	parentToken = "parent-fedcba9876543210"
)

// subjects is a fake subject table, safe to change while the hub reads it.
type subjects struct {
	mu    sync.Mutex
	m     map[string]store.Subject
	err   error // when set, every lookup fails with it (a database error)
	calls int   // lookups made
}

func (s *subjects) byHash(hash string) (store.Subject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.err != nil {
		return store.Subject{}, s.err
	}
	sub, ok := s.m[hash]
	if !ok {
		return store.Subject{}, store.ErrNotFound
	}
	return sub, nil
}

func (s *subjects) set(token string, sub store.Subject) {
	s.mu.Lock()
	s.m[auth.TokenHash(token)] = sub
	s.mu.Unlock()
}

func (s *subjects) fail(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

func (s *subjects) lookups() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func (s *subjects) remove(token string) {
	s.mu.Lock()
	delete(s.m, auth.TokenHash(token))
	s.mu.Unlock()
}

type fixture struct {
	hub  *push.Hub
	srv  *httptest.Server
	subs *subjects
}

// newHub starts a hub with short timings behind a test server.
func newHub(t *testing.T, maxSessions int) fixture {
	t.Helper()
	subs := &subjects{m: map[string]store.Subject{
		auth.TokenHash(phoneToken):  {Name: "phone", Role: "uploader"},
		auth.TokenHash(parentToken): {Name: "parent", Role: "follower"},
	}}
	hub := push.New(push.Config{
		Subject:          subs.byHash,
		PingInterval:     300 * time.Millisecond,
		PingTimeout:      200 * time.Millisecond,
		SubscribeTimeout: 500 * time.Millisecond,
		MaxSessions:      maxSessions,
	})
	srv := httptest.NewServer(hub)
	t.Cleanup(func() { hub.Close(); srv.Close() })
	return fixture{hub, srv, subs}
}

// client is a minimal Engine.IO polling client, as socket.io-client speaks it.
type client struct {
	t   *testing.T
	url string
	sid string
}

func (f fixture) url(q string) string { return f.srv.URL + "/socket.io/?EIO=4&" + q }

// handshake opens a polling session and returns the client and the open packet.
func (f fixture) handshake(t *testing.T) (*client, map[string]any) {
	t.Helper()
	code, body := get(t, f.url("transport=polling"))
	if code != 200 || !strings.HasPrefix(body, "0") {
		t.Fatalf("handshake: %d %q", code, body)
	}
	var open map[string]any
	if err := json.Unmarshal([]byte(body[1:]), &open); err != nil {
		t.Fatal(err)
	}
	return &client{t: t, url: f.url("transport=polling&sid=" + open["sid"].(string)), sid: open["sid"].(string)}, open
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// send POSTs packets.
func (c *client) send(packets ...string) int {
	c.t.Helper()
	resp, err := http.Post(c.url, "text/plain;charset=UTF-8", strings.NewReader(strings.Join(packets, "\x1e")))
	if err != nil {
		c.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// poll GETs the next packets.
func (c *client) poll() (int, []string) {
	c.t.Helper()
	code, body := get(c.t, c.url)
	return code, strings.Split(body, "\x1e")
}

// pollFor polls, answering pings, until a packet starts with prefix.
func (c *client) pollFor(prefix string) string {
	c.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		code, packets := c.poll()
		if code != 200 {
			c.t.Fatalf("poll while waiting for %q: %d %v", prefix, code, packets)
		}
		for _, p := range packets {
			if strings.HasPrefix(p, prefix) {
				return p
			}
			if p == "2" {
				c.send("3")
			}
		}
	}
	c.t.Fatalf("no packet %q", prefix)
	return ""
}

// subscribed connects to /storage and subscribes with token; it returns the ack.
func (c *client) subscribed(token string, collections string) string {
	c.t.Helper()
	c.send("40/storage,")
	c.pollFor("40/storage,")
	msg := `{"accessToken":"` + token + `"`
	if collections != "" {
		msg += `,"collections":` + collections
	}
	c.send(`42/storage,0["subscribe",` + msg + `}]`)
	return c.pollFor("43/storage,0")
}

func TestHandshake(t *testing.T) {
	f := newHub(t, 0)
	_, open := f.handshake(t)
	if open["pingInterval"] != float64(300) || open["pingTimeout"] != float64(200) ||
		open["maxPayload"] != float64(1000000) || len(open["upgrades"].([]any)) != 1 || open["upgrades"].([]any)[0] != "websocket" {
		t.Errorf("open packet: %v", open)
	}
	cases := []struct{ query, want string }{
		{"EIO=3&transport=polling", `{"code":5,"message":"Unsupported protocol version"}`},
		{"EIO=4&transport=carrier-pigeon", `{"code":0,"message":"Transport unknown"}`},
		{"EIO=4&transport=polling&sid=nope", `{"code":1,"message":"Session ID unknown"}`},
	}
	for _, c := range cases {
		code, body := get(t, f.srv.URL+"/socket.io/?"+c.query)
		if code != 400 || strings.TrimSpace(body) != c.want {
			t.Errorf("%s: %d %s", c.query, code, body)
		}
	}
}

func TestSubscribeAnswersAsNightscout(t *testing.T) {
	f := newHub(t, 0)
	cases := []struct{ token, collections, want string }{
		{phoneToken, `["devicestatus","entries","profile","treatments","foods","settings"]`, // what AAPS asks
			`43/storage,0[{"collections":["devicestatus","entries","profile","treatments","settings"],"success":true}]`},
		{parentToken, "", `43/storage,0[{"collections":["devicestatus","entries","food","profile","settings","treatments"],"success":true}]`},
		{"wrong-0000000000000000", `["entries"]`, `43/storage,0[{"message":"Missing or bad accessToken","success":false}]`},
		{"", `["entries"]`, `43/storage,0[{"message":"Missing or bad accessToken","success":false}]`},
		{phoneToken, `["boluses"]`, `43/storage,0[{"message":"Unauthorized to receive any collection","success":false}]`},
	}
	for _, c := range cases {
		cl, _ := f.handshake(t)
		if got := cl.subscribed(c.token, c.collections); got != c.want {
			t.Errorf("subscribe(%q, %s):\n got %s\nwant %s", c.token, c.collections, got, c.want)
		}
	}
}

func TestOtherNamespacesAreRefused(t *testing.T) {
	f := newHub(t, 0)
	cl, _ := f.handshake(t)
	cl.send("40/alarm,")
	if got := cl.pollFor("44/alarm,"); got != `44/alarm,{"message":"Invalid namespace"}` {
		t.Errorf("alarm: %s", got)
	}
}

func TestChangesReachSubscribersOnly(t *testing.T) {
	f := newHub(t, 0)
	entries, _ := f.handshake(t)
	entries.subscribed(phoneToken, `["entries"]`)
	treatments, _ := f.handshake(t)
	treatments.subscribed(parentToken, `["treatments"]`)

	f.hub.Publish("create", "entries", []byte(`{"identifier":"e1","sgv":120,"insulin":4.50}`), "")
	f.hub.Publish("delete", "treatments", nil, "t1")

	if got := entries.pollFor("42/storage,"); got != `42/storage,["create",{"colName":"entries","doc":{"identifier":"e1","sgv":120,"insulin":4.50}}]` {
		t.Errorf("entries socket: %s", got)
	}
	if got := treatments.pollFor("42/storage,"); got != `42/storage,["delete",{"colName":"treatments","identifier":"t1"}]` {
		t.Errorf("treatments socket: %s", got)
	}
}

func TestPingsKeepTheSessionAliveAndSilenceEndsIt(t *testing.T) {
	f := newHub(t, 0)
	alive, _ := f.handshake(t)
	alive.subscribed(phoneToken, `["entries"]`)
	quiet, _ := f.handshake(t)
	quiet.subscribed(phoneToken, `["entries"]`)

	// alive answers pings for a second (several ping intervals).
	end := time.Now().Add(time.Second)
	for time.Now().Before(end) {
		code, packets := alive.poll()
		if code != 200 {
			t.Fatalf("alive: %d %v", code, packets)
		}
		for _, p := range packets {
			if p == "2" {
				alive.send("3")
			}
		}
	}
	// quiet never polled or answered: gone.
	if code, _ := quiet.poll(); code != 400 {
		t.Errorf("quiet session still there: %d", code)
	}
	f.hub.Publish("create", "entries", []byte(`{"identifier":"e1"}`), "")
	if got := alive.pollFor("42/storage,"); !strings.Contains(got, `"e1"`) {
		t.Errorf("alive after pings: %s", got)
	}
}

func TestPingWithoutPongEndsTheSession(t *testing.T) {
	f := newHub(t, 0)
	cl, _ := f.handshake(t)
	cl.subscribed(phoneToken, `["entries"]`)
	got := ""
	for i := 0; i < 5 && got != "1"; i++ { // poll, never answer the ping
		_, packets := cl.poll()
		got = packets[len(packets)-1]
	}
	if got != "1" {
		t.Errorf("no close after an unanswered ping: %q", got)
	}
}

func TestNotSubscribingEndsTheSession(t *testing.T) {
	f := newHub(t, 0)
	cl, _ := f.handshake(t)
	cl.send("40/storage,") // connected, but never subscribes
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		code, packets := cl.poll()
		if code != 200 || packets[len(packets)-1] == "1" {
			return // closed
		}
		for _, p := range packets {
			if p == "2" {
				cl.send("3")
			}
		}
	}
	t.Error("an unsubscribed session stayed open")
}

func TestDeletedSubjectIsDroppedOnTheNextPush(t *testing.T) {
	f := newHub(t, 0)
	cl, _ := f.handshake(t)
	cl.subscribed(parentToken, `["entries"]`)
	f.subs.remove(parentToken)
	f.hub.Publish("create", "entries", []byte(`{"identifier":"e1"}`), "")
	// The session is gone: the next poll gets a close or "Session ID unknown", never the change.
	code, packets := cl.poll()
	gone := (code == 200 && packets[len(packets)-1] == "1") || code == 400
	if strings.Contains(strings.Join(packets, " "), "e1") || !gone {
		t.Errorf("deleted subject got %d %v", code, packets)
	}
}

func TestTooManySessions(t *testing.T) {
	f := newHub(t, 2)
	f.handshake(t)
	f.handshake(t)
	if code, body := get(t, f.url("transport=polling")); code != 503 {
		t.Errorf("third session: %d %s", code, body)
	}
}

// wsRead reads one text message.
func wsRead(t *testing.T, c *websocket.Conn) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, b, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("websocket read: %v", err)
	}
	return string(b)
}

func wsWrite(t *testing.T, c *websocket.Conn, s string) {
	t.Helper()
	if err := c.Write(context.Background(), websocket.MessageText, []byte(s)); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeToWebsocketAsAAPSDoes(t *testing.T) {
	f := newHub(t, 0)
	cl, _ := f.handshake(t)
	cl.subscribed(phoneToken, `["entries"]`)

	// A GET is waiting while the client probes the websocket.
	pollDone := make(chan []string)
	go func() { _, p := cl.poll(); pollDone <- p }()
	time.Sleep(50 * time.Millisecond)

	wsURL := "ws" + strings.TrimPrefix(f.url("transport=websocket&sid="+cl.sid), "http")
	ws, _, err := websocket.Dial(context.Background(), wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	wsWrite(t, ws, "2probe")
	if got := wsRead(t, ws); got != "3probe" {
		t.Fatalf("probe answer %q", got)
	}
	if p := <-pollDone; p[len(p)-1] != "6" {
		t.Errorf("waiting GET got %v, want a noop", p)
	}
	wsWrite(t, ws, "5")

	f.hub.Publish("update", "entries", []byte(`{"identifier":"e1","sgv":121}`), "")
	for {
		got := wsRead(t, ws)
		if got == "2" {
			wsWrite(t, ws, "3")
			continue
		}
		if got != `42/storage,["update",{"colName":"entries","doc":{"identifier":"e1","sgv":121}}]` {
			t.Errorf("over the websocket: %s", got)
		}
		break
	}
	if code, _ := cl.poll(); code != 400 {
		t.Errorf("polling after the upgrade: %d", code)
	}
}

func TestWebsocketFromTheStart(t *testing.T) {
	f := newHub(t, 0)
	ws, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.url("transport=websocket"), "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	open := wsRead(t, ws)
	if !strings.HasPrefix(open, `0{`) || !strings.Contains(open, `"upgrades":[]`) {
		t.Errorf("open: %s", open)
	}
	wsWrite(t, ws, "40/storage,")
	if got := wsRead(t, ws); !strings.HasPrefix(got, "40/storage,{\"sid\":") {
		t.Errorf("connect: %s", got)
	}
	wsWrite(t, ws, `42/storage,7["subscribe",{"accessToken":"`+parentToken+`","collections":["settings"]}]`)
	if got := wsRead(t, ws); got != `43/storage,7[{"collections":["settings"],"success":true}]` {
		t.Errorf("subscribe: %s", got)
	}
	f.hub.Publish("create", "settings", []byte(`{"identifier":"aaps_clientcontrol_1"}`), "")
	if got := wsRead(t, ws); !strings.Contains(got, "aaps_clientcontrol_1") {
		t.Errorf("event: %s", got)
	}

	// Silence (no pong) ends the session; the websocket is closed.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		_, b, err := ws.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				t.Error("websocket not closed after an unanswered ping")
			}
			break
		}
		_ = b // the ping, left unanswered
	}
}

func TestCloseEndsWaitingPolls(t *testing.T) {
	f := newHub(t, 0)
	cl, _ := f.handshake(t)
	cl.subscribed(phoneToken, `["entries"]`)
	done := make(chan []string)
	go func() { _, p := cl.poll(); done <- p }()
	time.Sleep(50 * time.Millisecond)
	f.hub.Close()
	select {
	case p := <-done:
		if p[len(p)-1] != "1" {
			t.Errorf("after Close: %v", p)
		}
	case <-time.After(2 * time.Second):
		t.Error("a waiting GET did not return on Close")
	}
	if code, _ := get(t, f.url("transport=polling")); code != 503 {
		t.Errorf("handshake after Close: %d", code)
	}
}

// upgrade runs AAPS's polling→websocket upgrade on cl and returns the websocket.
func (f fixture) upgrade(t *testing.T, cl *client) *websocket.Conn {
	t.Helper()
	ws, _, err := websocket.Dial(context.Background(), f.wsURL(cl.sid), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	wsWrite(t, ws, "2probe")
	if got := wsRead(t, ws); got != "3probe" {
		t.Fatalf("probe answer %q", got)
	}
	wsWrite(t, ws, "5")
	return ws
}

func (f fixture) wsURL(sid string) string {
	return "ws" + strings.TrimPrefix(f.url("transport=websocket&sid="+sid), "http")
}

// wsEvent reads from ws, answering pings, until an event arrives (3 s at most).
func wsEvent(t *testing.T, ws *websocket.Conn) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got := wsRead(t, ws)
		if got == "2" {
			wsWrite(t, ws, "3")
			continue
		}
		return got
	}
	t.Fatal("no event over the websocket")
	return ""
}

func TestASecondWebsocketForTheSameSessionIsRefused(t *testing.T) {
	f := newHub(t, 0)
	cl, _ := f.handshake(t)
	cl.subscribed(phoneToken, `["entries"]`)
	f.upgrade(t, cl)
	if ws, resp, err := websocket.Dial(context.Background(), f.wsURL(cl.sid), nil); err == nil {
		ws.CloseNow()
		t.Error("a second websocket with the same sid was accepted")
	} else if resp == nil || resp.StatusCode != 400 {
		t.Errorf("second websocket: %v %v", resp, err)
	}
}

func TestSubscribingWithAnotherTokenDropsWhatTheFirstWasGranted(t *testing.T) {
	f := newHub(t, 0)
	f.subs.set("stranger-0000000000000000", store.Subject{Name: "stranger", Role: "nobody"}) // a role with no permissions
	cl, _ := f.handshake(t)
	cl.subscribed(phoneToken, `["settings"]`)
	cl.send(`42/storage,1["subscribe",{"accessToken":"stranger-0000000000000000","collections":["settings"]}]`)
	if got := cl.pollFor("43/storage,1"); !strings.Contains(got, `"success":false`) {
		t.Errorf("second subscribe: %s", got)
	}
	f.hub.Publish("create", "settings", []byte(`{"identifier":"secret"}`), "")
	_, packets := cl.poll()
	if strings.Contains(strings.Join(packets, " "), "secret") {
		t.Errorf("the first token's grant carried over: %v", packets)
	}
}

func TestARoleThatMayNoLongerReadEndsTheSession(t *testing.T) {
	f := newHub(t, 0)
	cl, _ := f.handshake(t)
	cl.subscribed(parentToken, `["treatments"]`)
	f.subs.set(parentToken, store.Subject{Name: "parent", Role: "nobody"})
	f.hub.Publish("create", "treatments", []byte(`{"identifier":"t1"}`), "")
	code, packets := cl.poll()
	if strings.Contains(strings.Join(packets, " "), "t1") || (code == 200 && packets[len(packets)-1] != "1") {
		t.Errorf("after the role changed: %d %v", code, packets)
	}
}

func TestADatabaseErrorDoesNotDropFollowers(t *testing.T) {
	f := newHub(t, 0)
	cl, _ := f.handshake(t)
	cl.subscribed(parentToken, `["entries"]`)
	f.subs.fail(errors.New("database is locked"))
	f.hub.Publish("create", "entries", []byte(`{"identifier":"e1"}`), "")
	if got := cl.pollFor("42/storage,"); !strings.Contains(got, `"e1"`) {
		t.Errorf("event during a database error: %s", got)
	}
}

func TestOneLookupPerTokenPerPush(t *testing.T) {
	f := newHub(t, 0)
	for i := 0; i < 3; i++ {
		cl, _ := f.handshake(t)
		cl.subscribed(parentToken, `["entries"]`)
	}
	before := f.subs.lookups()
	f.hub.Publish("create", "entries", []byte(`{"identifier":"e1"}`), "")
	if n := f.subs.lookups() - before; n != 1 {
		t.Errorf("%d lookups for three sessions with one token, want 1", n)
	}
}

func TestResubscribingAfterLeavingStorageLaterThanTheTimeout(t *testing.T) {
	f := newHub(t, 0)
	cl, _ := f.handshake(t)
	cl.subscribed(phoneToken, `["entries"]`)
	end := time.Now().Add(700 * time.Millisecond) // past the 500 ms subscribe timeout
	for time.Now().Before(end) {
		code, packets := cl.poll()
		if code != 200 {
			t.Fatalf("poll: %d %v", code, packets)
		}
		for _, p := range packets {
			if p == "2" {
				cl.send("3")
			}
		}
	}
	cl.send("41/storage,")
	if got := cl.subscribed(phoneToken, `["entries"]`); !strings.Contains(got, `"success":true`) {
		t.Errorf("subscribe again: %s", got)
	}
}

func TestAPollStillWaitingAfterTheUpgradeLeavesTheEventsToTheWebsocket(t *testing.T) {
	f := newHub(t, 0)
	cl, _ := f.handshake(t)
	cl.subscribed(phoneToken, `["entries"]`)

	ws, _, err := websocket.Dial(context.Background(), f.wsURL(cl.sid), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	wsWrite(t, ws, "2probe")
	wsRead(t, ws) // 3probe
	cl.poll()     // takes the noop
	late := make(chan []string)
	go func() { _, p := cl.poll(); late <- p }() // a GET that starts after the noop
	time.Sleep(50 * time.Millisecond)
	wsWrite(t, ws, "5")
	time.Sleep(50 * time.Millisecond)

	f.hub.Publish("create", "entries", []byte(`{"identifier":"e1"}`), "")
	if got := wsEvent(t, ws); !strings.Contains(got, `"e1"`) {
		t.Errorf("websocket got %s", got)
	}
	select {
	case p := <-late:
		if strings.Contains(strings.Join(p, " "), "e1") {
			t.Errorf("the stale GET took the event: %v", p)
		}
	case <-time.After(2 * time.Second):
		t.Error("the stale GET did not end")
	}
}

func TestWaitReturnsOnceWebsocketsHaveEnded(t *testing.T) {
	f := newHub(t, 0)
	cl, _ := f.handshake(t)
	cl.subscribed(phoneToken, `["entries"]`)
	f.upgrade(t, cl)
	f.hub.Close()
	done := make(chan struct{})
	go func() { f.hub.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Error("Wait did not return after Close")
	}
}

func TestAWrongTokenDelaysTheAddressAndSubject(t *testing.T) {
	subs := &subjects{m: map[string]store.Subject{auth.TokenHash(phoneToken): {Name: "phone", Role: "uploader"}}}
	th := guard.NewThrottle(nil)
	hub := push.New(push.Config{Subject: subs.byHash, Guard: th})
	srv := httptest.NewServer(guard.Middleware(hub, false))
	t.Cleanup(func() { hub.Close(); srv.Close() })
	f := fixture{hub, srv, subs}

	cl, _ := f.handshake(t)
	if got := cl.subscribed("phone-ffffffffffffffff", `["entries"]`); !strings.Contains(got, `"Missing or bad accessToken"`) {
		t.Errorf("wrong token: %s", got)
	}
	cl2, _ := f.handshake(t)
	if got := cl2.subscribed(phoneToken, `["entries"]`); !strings.Contains(got, "Too many failed logins, try again in 1 s") {
		t.Errorf("right token while delayed: %s", got)
	}
}

// alarmFixture is a hub with alarms: input is what AlarmInput answers.
type alarmFixture struct {
	fixture
	mu      sync.Mutex
	input   alarm.Input
	snoozed []string
}

func (a *alarmFixture) set(in alarm.Input) {
	a.mu.Lock()
	a.input = in
	a.mu.Unlock()
}

func newAlarmHub(t *testing.T) *alarmFixture {
	t.Helper()
	a := &alarmFixture{}
	subs := &subjects{m: map[string]store.Subject{
		auth.TokenHash(phoneToken):  {Name: "phone", Role: "uploader"},
		auth.TokenHash(parentToken): {Name: "parent", Role: "follower"},
	}}
	hub := push.New(push.Config{
		Subject:      subs.byHash,
		PingInterval: 300 * time.Millisecond, PingTimeout: 200 * time.Millisecond, SubscribeTimeout: 500 * time.Millisecond,
		Alarms: &alarm.Tracker{},
		AlarmInput: func() (alarm.Input, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.input, nil
		},
		Snoozed: func(subject string, level int, group string, d time.Duration) {
			a.mu.Lock()
			a.snoozed = append(a.snoozed, fmt.Sprintf("%s %d %s %s", subject, level, group, d))
			a.mu.Unlock()
		},
	})
	srv := httptest.NewServer(hub)
	t.Cleanup(func() { hub.Close(); srv.Close() })
	a.fixture = fixture{hub, srv, subs}
	return a
}

// glucoseNow is an alarm input with one reading of sgv taken now.
func glucoseNow(sgv float64) alarm.Input {
	return alarm.Input{Readings: []store.Reading{{Date: time.Now().UnixMilli(), SGV: sgv}},
		Ranges: store.DefaultRanges, Settings: store.DefaultAlarms, Units: "mgdl"}
}

// alarmSubscribed connects to /alarm and subscribes with token; it returns the ack.
func (c *client) alarmSubscribed(token string) string {
	c.t.Helper()
	c.send("40/alarm,")
	c.pollFor("40/alarm,")
	c.send(`42/alarm,0["subscribe",{"accessToken":"` + token + `"}]`)
	return c.pollFor("43/alarm,0")
}

func TestAlarmSubscribe(t *testing.T) {
	a := newAlarmHub(t)
	cl, _ := a.handshake(t)
	if got := cl.alarmSubscribed(parentToken); got != `43/alarm,0[{"message":"Subscribed for alarms","success":true}]` {
		t.Errorf("follower: %s", got)
	}
	bad, _ := a.handshake(t)
	if got := bad.alarmSubscribed("nobody-0000000000000000"); !strings.Contains(got, `"success":false`) {
		t.Errorf("bad token: %s", got)
	}
}

// A reading published on /storage updates the alarms; subscribers get them.
func TestAReadingRaisesAnAlarm(t *testing.T) {
	a := newAlarmHub(t)
	cl, _ := a.handshake(t)
	cl.alarmSubscribed(parentToken)
	a.set(glucoseNow(50))
	a.hub.Publish("create", "entries", []byte(`{"sgv":50}`), "")
	got := cl.pollFor("42/alarm,")
	if !strings.HasPrefix(got, `42/alarm,["urgent_alarm",{"level":2,"title":"Urgent LOW 50 mg/dL"`) || !strings.Contains(got, `"eventName":"low"`) {
		t.Errorf("alarm: %s", got)
	}
	// A phone that subscribes now gets it at once.
	late, _ := a.handshake(t)
	late.send("40/alarm,")
	late.pollFor("40/alarm,")
	late.send(`42/alarm,1["subscribe",{"accessToken":"` + phoneToken + `"}]`)
	if got := late.pollFor("42/alarm,"); !strings.HasPrefix(got, `42/alarm,["urgent_alarm"`) {
		t.Errorf("late subscriber: %s", got)
	}
}

// A snooze silences the alarm for everyone and tells the others with a clear.
func TestASnoozeClearsTheOthers(t *testing.T) {
	a := newAlarmHub(t)
	one, _ := a.handshake(t)
	one.alarmSubscribed(parentToken)
	two, _ := a.handshake(t)
	two.alarmSubscribed(phoneToken)
	a.set(glucoseNow(60))
	a.hub.Publish("create", "entries", nil, "")
	one.pollFor(`42/alarm,["alarm"`)
	two.pollFor(`42/alarm,["alarm"`)
	one.send(`42/alarm,["ack",1,"default",1800000]`)
	if got := two.pollFor("42/alarm,"); !strings.HasPrefix(got, `42/alarm,["clear_alarm",{"level":0,"title":"All Clear"`) {
		t.Errorf("the other phone: %s", got)
	}
	a.mu.Lock()
	snoozed := strings.Join(a.snoozed, ";")
	a.mu.Unlock()
	if snoozed != "parent 1 default 30m0s" {
		t.Errorf("snoozed: %q", snoozed)
	}
	// Still low, but snoozed: the next reading sends nothing new.
	a.hub.Publish("create", "entries", nil, "")
	a.hub.Publish("create", "treatments", []byte(`{"eventType":"Announcement","notes":"site change"}`), "")
	if got := two.pollFor("42/alarm,"); !strings.HasPrefix(got, `42/alarm,["announcement"`) || !strings.Contains(got, `"message":"site change"`) {
		t.Errorf("after the snooze: %s", got)
	}
}

// A client that has not subscribed may not snooze.
func TestOnlySubscribersSnooze(t *testing.T) {
	a := newAlarmHub(t)
	cl, _ := a.handshake(t)
	cl.send("40/alarm,")
	cl.pollFor("40/alarm,")
	cl.send(`42/alarm,["ack",1,"default",1800000]`)
	time.Sleep(50 * time.Millisecond)
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.snoozed) != 0 {
		t.Errorf("snoozed without subscribing: %v", a.snoozed)
	}
}

// A phone that subscribes while the no-data alarm is in force gets it at once.
func TestASubscriberGetsNoDataAtOnce(t *testing.T) {
	a := newAlarmHub(t)
	in := glucoseNow(120)
	in.Readings[0].Date = time.Now().Add(-16 * time.Minute).UnixMilli()
	a.set(in)
	a.hub.RefreshAlarms() // as main does at the start: nobody is subscribed yet
	cl, _ := a.handshake(t)
	cl.send("40/alarm,")
	cl.pollFor("40/alarm,")
	cl.send(`42/alarm,["subscribe",{"accessToken":"` + parentToken + `"}]`) // no ack id: the alarm is the next event
	if got := cl.pollFor("42/alarm,"); !strings.HasPrefix(got, `42/alarm,["alarm",{"level":1,"title":"Warning: no data for 16 min"`) {
		t.Errorf("no data: %s", got)
	}
}

// No new reading: time alone raises the no-data alarm, found by a ping. The
// reading is a moment short of 15 minutes old; the next ping (300 ms) finds it.
func TestPingsFindNoData(t *testing.T) {
	a := newAlarmHub(t)
	in := glucoseNow(120)
	in.Readings[0].Date = time.Now().Add(-15*time.Minute + 150*time.Millisecond).UnixMilli()
	a.set(in)
	a.hub.RefreshAlarms()
	cl, _ := a.handshake(t)
	if got := cl.alarmSubscribed(parentToken); strings.Contains(got, "42/alarm") {
		t.Fatalf("an alarm before 15 minutes: %s", got)
	}
	if got := cl.pollFor("42/alarm,"); !strings.HasPrefix(got, `42/alarm,["alarm",{"level":1,"title":"Warning: no data for 15 min"`) {
		t.Errorf("no data: %s", got)
	}
}
