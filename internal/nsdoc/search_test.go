package nsdoc_test

import (
	"testing"

	"sucrose/internal/nsdoc"
)

func TestFilterValue(t *testing.T) {
	cases := []struct {
		field, raw string
		want       any
	}{
		{"sgv", "120", float64(120)},
		{"sgv", " 12.5 ", 12.5},
		{"sgv", "1e3", float64(1000)},
		{"sgv", "0x10", float64(0)}, // JavaScript's parseFloat stops at the x
		{"sgv", "12abc", "12abc"},
		{"sgv", "1e400", "1e400"}, // not finite: stays text
		{"sgv", "", ""},
		{"isValid", "true", true},
		{"isValid", "false", false},
		{"type", "sgv", "sgv"},
		{"type", "'120'", "120"}, // single quotes keep a number as text
		{"type", "'true'", "true"},
		{"date", "1766577600000", int64(1766577600000)},
		{"date", "1766577600", int64(1766577600000)}, // seconds
		{"srvModified", "2025-12-24T13:00:00+01:00", int64(1766577600000)},
		{"date", "soon", "soon"},
		{"created_at", "2025-12-24T13:00:00+01:00", "2025-12-24T12:00:00.000Z"},
		{"created_at", "1766577600000", "2025-12-24T12:00:00.000Z"},
		{"created_at", "x", "x"},
	}
	for _, c := range cases {
		if got := nsdoc.FilterValue(c.field, c.raw); got != c.want {
			t.Errorf("FilterValue(%q, %q) = %#v, want %#v", c.field, c.raw, got, c.want)
		}
	}
}

func TestValidFieldName(t *testing.T) {
	for _, ok := range []string{"sgv", "created_at", "boluscalc.carbs", "a1.b_2.C"} {
		if !nsdoc.ValidFieldName(ok) {
			t.Errorf("ValidFieldName(%q) = false", ok)
		}
	}
	for _, bad := range []string{"", ".", "a.", ".a", "a..b", "a b", "a$b", "a-b", "a[0]", "ä"} {
		if nsdoc.ValidFieldName(bad) {
			t.Errorf("ValidFieldName(%q) = true", bad)
		}
	}
}

func TestProject(t *testing.T) {
	in := `{"identifier":"x","date":1,"sgv":120,"direction":"Flat",
		"boluscalc":{"carbs":45,"insulin":4.5},"notes":null,
		"list":[{"a":1,"b":2},{"a":3,"c":4}],"text":"t"}`
	cases := []struct {
		fields []string
		want   string
	}{
		{[]string{"sgv", "direction"}, `{"direction":"Flat","sgv":120}`},
		{[]string{"boluscalc.carbs"}, `{"boluscalc":{"carbs":45}}`},
		{[]string{"boluscalc"}, `{"boluscalc":{"carbs":45,"insulin":4.5}}`},
		{[]string{"list.a"}, `{"list":[{"a":1},{"a":3}]}`},
		{[]string{"notes.x", "text.y"}, `{}`}, // null and text have nothing below them
		{[]string{"missing"}, `{}`},
	}
	for _, c := range cases {
		d := doc(t, in)
		nsdoc.Project(d, c.fields)
		if got := encode(d); got != c.want {
			t.Errorf("Project(%v) = %s, want %s", c.fields, got, c.want)
		}
	}
}

func TestValueText(t *testing.T) {
	for _, c := range []struct {
		raw, want string
	}{{"1.50", "1.5"}, {"120", "120"}, {"true", "true"}, {"sgv|mbg", "sgv|mbg"}, {"'7'", "7"}} {
		if got := nsdoc.ValueText(nsdoc.FilterValue("x", c.raw)); got != c.want {
			t.Errorf("ValueText(FilterValue(%q)) = %q, want %q", c.raw, got, c.want)
		}
	}
	if got := nsdoc.ValueText(nsdoc.FilterValue("date", "1766577600")); got != "1766577600000" {
		t.Errorf("date: %q", got)
	}
}
