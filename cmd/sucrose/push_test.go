package main_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// eio is a minimal Engine.IO polling client against the real binary.
type eio struct {
	t   *testing.T
	url string
}

func eioOpen(t *testing.T, base string) *eio {
	t.Helper()
	resp, err := http.Get(base + "/socket.io/?EIO=4&transport=polling")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var open struct{ Sid string }
	if resp.StatusCode != 200 || len(b) < 2 || json.Unmarshal(b[1:], &open) != nil {
		t.Fatalf("handshake: %d %s", resp.StatusCode, b)
	}
	return &eio{t, base + "/socket.io/?EIO=4&transport=polling&sid=" + open.Sid}
}

func (c *eio) send(packet string) {
	c.t.Helper()
	resp, err := http.Post(c.url, "text/plain", strings.NewReader(packet))
	if err != nil {
		c.t.Fatal(err)
	}
	resp.Body.Close()
}

// waitFor polls until a packet starts with prefix.
func (c *eio) waitFor(prefix string) string {
	c.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(c.url)
		if err != nil {
			c.t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		for _, p := range strings.Split(string(b), "\x1e") {
			if strings.HasPrefix(p, prefix) {
				return p
			}
		}
	}
	c.t.Fatalf("no %q", prefix)
	return ""
}

func TestFollowerSocketGetsTheUpload(t *testing.T) {
	db := tempDB(t)
	phone := addSubject(t, db, "phone", "uploader")
	parent := addSubject(t, db, "parent", "follower")
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	base := "http://" + s.addr

	// The follower subscribes as AAPS does.
	sock := eioOpen(t, base)
	sock.send("40/storage,")
	sock.waitFor("40/storage,")
	sock.send(`42/storage,0["subscribe",{"accessToken":"` + parent + `","collections":["devicestatus","entries","profile","treatments","foods","settings"]}]`)
	if ack := sock.waitFor("43/storage,0"); !strings.Contains(ack, `"success":true`) {
		t.Fatalf("subscribe: %s", ack)
	}

	// The phone uploads a treatment; the follower's socket gets it.
	jwt, _ := requestJWT(t, base, phone)
	if code, body := apiSend(t, "POST", base+"/api/v3/treatments", jwt,
		`{"identifier":"t1","date":1766577600000,"utcOffset":60,"app":"AAPS","eventType":"Meal Bolus","carbs":45}`); code != 201 {
		t.Fatalf("upload: %d %v", code, body)
	}
	event := sock.waitFor("42/storage,")
	if !strings.HasPrefix(event, `42/storage,["create",{"colName":"treatments","doc":{`) || !strings.Contains(event, `"carbs":45`) {
		t.Errorf("event: %s", event)
	}

	// A long-poll is waiting: SIGTERM still ends the server at once, and the
	// waiting poll gets its answer (a close) instead of being cut off.
	answer := make(chan string, 1)
	go func() {
		resp, err := http.Get(sock.url)
		if err != nil {
			answer <- "error: " + err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		answer <- string(b)
	}()
	time.Sleep(200 * time.Millisecond) // let the GET reach the server and wait
	// Well under the poll's 25 s. Up to the 3 s grace is allowed: the client
	// sometimes opens a spare connection it never uses, which the server
	// closes only after that grace.
	start := time.Now()
	if code := s.stop(t); code != 0 || time.Since(start) > 4*time.Second {
		t.Errorf("stop with a waiting poll: exit %d after %v", code, time.Since(start))
	}
	select {
	case got := <-answer:
		if got != "1" {
			t.Errorf("the waiting poll got %q, want a close (1)", got)
		}
	case <-time.After(2 * time.Second):
		t.Error("the waiting poll got no answer")
	}
}

// The whole path of an alarm: the phone uploads a low reading, the follower's
// /alarm socket gets it, snoozes it, and the snooze is in the Admin log.
func TestFollowerGetsAnAlarmAndSnoozesIt(t *testing.T) {
	db := tempDB(t)
	phone := addSubject(t, db, "phone", "uploader")
	parent := addSubject(t, db, "parent", "follower")
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0", "-dev-user", "alice")
	base := "http://" + s.addr

	sock := eioOpen(t, base)
	sock.send("40/alarm,")
	sock.waitFor("40/alarm,")
	sock.send(`42/alarm,0["subscribe",{"accessToken":"` + parent + `"}]`)
	if ack := sock.waitFor("43/alarm,0"); !strings.Contains(ack, `"success":true`) {
		t.Fatalf("subscribe: %s", ack)
	}
	jwt, _ := requestJWT(t, base, phone)
	now := time.Now().UnixMilli()
	if code, body := apiSend(t, "POST", base+"/api/v3/entries", jwt,
		`{"date":`+strconv.FormatInt(now, 10)+`,"app":"AAPS","device":"test","type":"sgv","sgv":50,"direction":"SingleDown"}`); code != 201 {
		t.Fatalf("upload: %d %v", code, body)
	}
	if event := sock.waitFor("42/alarm,"); !strings.HasPrefix(event, `42/alarm,["urgent_alarm",{"level":2,"title":"Urgent LOW 50 mg/dL"`) {
		t.Fatalf("alarm: %s", event)
	}
	sock.send(`42/alarm,["ack",2,"default",900000]`)
	if event := sock.waitFor("42/alarm,"); !strings.HasPrefix(event, `42/alarm,["clear_alarm"`) {
		t.Errorf("after the snooze: %s", event)
	}
	resp, err := http.Get(base + "/log?kind=admin")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), `"action":"alarm.snooze"`) || !strings.Contains(string(b), `"minutes":15`) {
		t.Errorf("admin log: %s", b)
	}
}
