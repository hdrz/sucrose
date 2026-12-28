package auth_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"sucrose/internal/auth"
)

func TestRolePermissions(t *testing.T) {
	cases := []struct {
		role, permission string
		want             bool
	}{
		{"uploader", "api:entries:create", true},
		{"uploader", "api:settings:admin", true},
		{"follower", "api:entries:read", true},
		{"follower", "api:treatments:read", true},
		{"follower", "api:entries:create", false},
		{"follower", "api:treatments:delete", false},
		{"follower", "api:settings:create", true},
		{"follower", "api:settings:update", true},
		{"follower", "api:settings:admin", true},
		{"nobody", "api:entries:read", false}, // unknown role: nothing
	}
	for _, c := range cases {
		perms, _ := auth.RolePermissions(c.role)
		if got := auth.Permitted(perms, c.permission); got != c.want {
			t.Errorf("%s may %s = %v, want %v", c.role, c.permission, got, c.want)
		}
	}
	if _, ok := auth.RolePermissions("nobody"); ok {
		t.Error("RolePermissions(nobody) ok = true, want false")
	}
}

func TestPermittedMatchesPartByPart(t *testing.T) {
	cases := []struct {
		granted, want string
		ok            bool
	}{
		{"*", "api:entries:read", true},
		{"api:*:read", "api:entries:read", true},
		{"api:*:read", "api:entries:create", false},
		{"api:settings", "api:settings:create", true}, // shorter covers everything below
		{"api:entries:read", "api:entries", false},    // longer does not cover the shorter
		{"api:entries:read", "api:treatments:read", false},
		{"*:*:read", "api:entries:read", true},
	}
	for _, c := range cases {
		if got := auth.Permitted([]string{c.granted}, c.want); got != c.ok {
			t.Errorf("Permitted([%s], %s) = %v, want %v", c.granted, c.want, got, c.ok)
		}
	}
	if auth.Permitted(nil, "api:entries:read") {
		t.Error("no permissions permit something")
	}
}

func TestNewAccessTokenLooksLikeNightscouts(t *testing.T) {
	tok, err := auth.NewAccessToken("MyPhone_With_Long_Name")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^myphone_wi-[0-9a-f]{16}$`).MatchString(tok) {
		t.Errorf("token %q, want <first 10 of name, lower case>-<16 hex>", tok)
	}
	other, _ := auth.NewAccessToken("MyPhone_With_Long_Name")
	if other == tok {
		t.Error("two tokens for the same name are equal; the hex part must be random")
	}
	sum := sha256.Sum256([]byte(tok))
	if got := auth.TokenHash(tok); got != hex.EncodeToString(sum[:]) {
		t.Errorf("TokenHash = %s, want SHA-256 hex", got)
	}
}

func TestSubjectNames(t *testing.T) {
	for _, ok := range []string{"phone", "xdrip_2", "A1"} {
		if err := auth.CheckSubjectName(ok); err != nil {
			t.Errorf("CheckSubjectName(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "my phone", "a-b", "é", strings.Repeat("a", 31)} {
		if err := auth.CheckSubjectName(bad); err == nil {
			t.Errorf("CheckSubjectName(%q) = nil, want an error", bad)
		}
	}
}

var jwtKey = []byte("0123456789abcdef0123456789abcdef")

func TestJWTRoundTrip(t *testing.T) {
	now := time.Unix(1766577600, 0)
	jwt, iat, exp := auth.SignJWT(jwtKey, "phone-0123456789abcdef", now)
	if iat != now.Unix() || exp != now.Add(8*time.Hour).Unix() {
		t.Errorf("iat, exp = %d, %d; want now and now + 8 h", iat, exp)
	}

	// The payload is what Nightscout puts there: accessToken, iat, exp.
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt %q has %d parts, want 3", jwt, len(parts))
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var payload map[string]any
	json.Unmarshal(raw, &payload)
	if payload["accessToken"] != "phone-0123456789abcdef" || payload["iat"] != float64(iat) || payload["exp"] != float64(exp) {
		t.Errorf("payload = %v", payload)
	}

	got, err := auth.VerifyJWT(jwtKey, jwt, now.Add(8*time.Hour-time.Second))
	if err != nil || got != "phone-0123456789abcdef" {
		t.Errorf("VerifyJWT just before expiry = %q, %v", got, err)
	}
}

func TestJWTRejected(t *testing.T) {
	now := time.Unix(1766577600, 0)
	good, _, _ := auth.SignJWT(jwtKey, "phone-0123456789abcdef", now)
	parts := strings.Split(good, ".")

	b64 := base64.RawURLEncoding.EncodeToString
	otherPayload := b64([]byte(`{"accessToken":"admin-0000000000000000","iat":1766577600,"exp":1766606400}`))
	noneHeader := b64([]byte(`{"alg":"none","typ":"JWT"}`))

	cases := map[string]struct {
		jwt string
		now time.Time
	}{
		"expired":           {good, now.Add(8 * time.Hour)},
		"other key":         {func() string { j, _, _ := auth.SignJWT([]byte("another key"), "phone-0123456789abcdef", now); return j }(), now},
		"changed payload":   {parts[0] + "." + otherPayload + "." + parts[2], now},
		"alg none":          {noneHeader + "." + parts[1] + ".", now},
		"bad signature b64": {parts[0] + "." + parts[1] + ".%%%", now},
		"two parts":         {parts[0] + "." + parts[1], now},
		"empty":             {"", now},
		"access token":      {"phone-0123456789abcdef", now},
	}
	for name, c := range cases {
		got, err := auth.VerifyJWT(jwtKey, c.jwt, c.now)
		want := auth.ErrBadJWT
		if name == "expired" {
			want = auth.ErrExpiredJWT // our own JWT, only old: no sign of guessing
		}
		if err != want {
			t.Errorf("%s: VerifyJWT = %q, %v; want %v", name, got, err, want)
		}
	}
}

func TestSHA1Hex(t *testing.T) {
	// Reference from the shell: echo -n "parent-0123456789abcdef" | sha1sum
	if got := auth.SHA1Hex("parent-0123456789abcdef"); got != "b98369b4fea43f30c11188120f85fa6d20851ee3" {
		t.Errorf("SHA1Hex = %q", got)
	}
}

func TestSecretEntropyAsNightscout(t *testing.T) {
	// fast-password-entropy: length × log2(size of the character classes used),
	// rounded. Classes: a-z 26, A-Z 26, 0-9 10, anything else 33.
	cases := []struct {
		secret string
		bits   int
	}{
		{"aaaaaaaaaaaa", 56},  // 12 × log2(26) = 56.4
		{"aaaaaaaaaaaaa", 61}, // 13 × 4.70
		{"Aa1aaaaaaaaa", 71},  // 12 × log2(62) = 71.5
		{"Aa1!aaaaaaaa", 79},  // 12 × log2(95) = 78.8
		{"123456789012", 40},  // 12 × log2(10) = 39.9
		{"", 0},
	}
	for _, c := range cases {
		if got := auth.SecretEntropy(c.secret); got != c.bits {
			t.Errorf("SecretEntropy(%q) = %d, want %d", c.secret, got, c.bits)
		}
	}
}

func TestCheckV1Secret(t *testing.T) {
	if err := auth.CheckV1Secret("short-11-ch"); err == nil {
		t.Error("11 characters accepted")
	}
	if err := auth.CheckV1Secret("twelve-chars"); err != nil {
		t.Errorf("12 characters refused: %v", err)
	}
}
