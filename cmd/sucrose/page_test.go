package main_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestThePageShowsTheUpload(t *testing.T) {
	db := tempDB(t)
	runWithInput(t, "secret-one-1\n", "webuser", "add", "-db", db, "alice")
	phone := addSubject(t, db, "phone", "uploader")
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	base := "http://" + s.addr
	jwt, _ := requestJWT(t, base, phone)
	date := strconv.FormatInt(time.Now().Add(-5*time.Minute).UnixMilli(), 10)
	apiSend(t, "POST", base+"/api/v3/entries", jwt,
		`{"date":`+date+`,"utcOffset":0,"app":"AAPS","device":"G6","type":"sgv","sgv":123,"direction":"Flat"}`)
	apiSend(t, "POST", base+"/api/v3/treatments", jwt,
		`{"date":`+date+`,"utcOffset":0,"app":"AAPS","eventType":"Meal Bolus","carbs":45,"insulin":4.5}`)

	from := strconv.FormatInt(time.Now().Add(-3*time.Hour).Unix(), 10)
	to := strconv.FormatInt(time.Now().Unix()+60, 10)
	req, _ := http.NewRequest("GET", base+"/data?from="+from+"&to="+to, nil)
	req.SetBasicAuth("alice", "secret-one-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var d struct{ Glucose, Carbs, Bolus, SMB [][2]float64 }
	json.NewDecoder(resp.Body).Decode(&d)
	resp.Body.Close()
	if resp.StatusCode != 200 || len(d.Glucose) != 1 || d.Glucose[0][1] != 123 || len(d.Carbs) != 1 || d.Carbs[0][1] != 45 ||
		len(d.Bolus) != 1 || d.Bolus[0][1] != 4.5 {
		t.Errorf("/data: %d %+v", resp.StatusCode, d)
	}

	// The statistics are computed by the server, in the browser's time zone.
	req, _ = http.NewRequest("GET", base+"/stats?days=7&tz=Europe/Berlin", nil)
	req.SetBasicAuth("alice", "secret-one-1")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Days  int
		Daily []struct{ Date string }
	}
	json.NewDecoder(resp.Body).Decode(&st)
	resp.Body.Close()
	if resp.StatusCode != 200 || st.Days != 7 || len(st.Daily) != 7 {
		t.Errorf("/stats: %d %+v", resp.StatusCode, st)
	}

	// The ranges setting is saved (by the user's name) and read back by the pages.
	form := url.Values{"unit": {"mgdl"}, "veryLow": {"55"}, "low": {"72"}, "target": {"110"}, "high": {"160"}, "veryHigh": {"240"}}
	req, _ = http.NewRequest("POST", base+"/admin", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth("alice", "secret-one-1")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 303 {
		t.Fatalf("save ranges: %d", resp.StatusCode)
	}
	for path, want := range map[string]string{
		"/ranges":  `{"veryLow":55,"low":72,"target":110,"high":160,"veryHigh":240,"units":"mgdl"}`,
		"/log":     `"action":"config.ranges"`,
		"/profile": `"switches":[]`,
	} {
		req, _ = http.NewRequest("GET", base+path, nil)
		req.SetBasicAuth("alice", "secret-one-1")
		resp, _ = http.DefaultClient.Do(req)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !strings.Contains(string(b), want) {
			t.Errorf("%s: %s", path, b)
		}
	}
}
