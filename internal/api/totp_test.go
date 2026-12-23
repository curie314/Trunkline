package api

import (
	"fmt"
	"testing"
	"time"
)

func TestTOTPVectors(t *testing.T) { // RFC 6238 appendix B, last six digits
	key := []byte("12345678901234567890")
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 20000000000: "353130"} {
		if got := totpCode(key, at/30); got != want {
			t.Errorf("%d: %s, want %s", at, got, want)
		}
	}
	s := b32.EncodeToString(key)
	if totpStep(s, "287082", time.Unix(89, 0)) != 1 || totpStep(s, "287082", time.Unix(120, 0)) != 0 || totpStep("", "", time.Now()) != 0 {
		t.Error("time window")
	}
}

func TestPhoneCode(t *testing.T) {
	s, login := start(t)
	admin, _ := login("admin", "first-run-secret")
	old, _ := login("admin", "first-run-secret")
	if c := admin.do("POST", "/totp/start", M{"password": "wrong"}, nil); c != 400 {
		t.Fatal(c)
	}
	var st struct {
		Secret, Path string
		Size         int
	}
	if c := admin.do("POST", "/totp/start", M{"password": "first-run-secret"}, &st); c != 200 || st.Path == "" || st.Size < 21 {
		t.Fatal(c, st)
	}
	key, _ := b32.DecodeString(st.Secret)
	// Fixed codes, because the clock may reach the next 30 seconds while this runs.
	step := time.Now().Unix() / 30
	first, second := totpCode(key, step), totpCode(key, step+1)
	if c := admin.do("POST", "/totp/enable", M{"code": "000000"}, nil); c != 400 {
		t.Fatal(c)
	}
	// Not on yet: the password alone still works.
	if _, c := login("admin", "first-run-secret"); c != 200 {
		t.Fatal(c)
	}
	var on struct{ Recovery []string }
	if c := admin.do("POST", "/totp/enable", M{"code": first}, &on); c != 200 || len(on.Recovery) != 8 {
		t.Fatal(c, on)
	}
	if old.do("GET", "/me", nil, nil) != 401 || admin.do("GET", "/me", nil, nil) != 200 {
		t.Error("only the session that turned it on should stay")
	}
	try := func(code string) (int, bool) {
		var r struct {
			NeedCode bool `json:"need_code"`
		}
		c, _ := login("nobody", "x")
		return c.do("POST", "/login", M{"username": "admin", "password": "first-run-secret", "code": code}, &r), r.NeedCode
	}
	if c, need := try(""); c != 401 || !need {
		t.Error(c, need)
	}
	if c, _ := try("123"); c != 401 {
		t.Error(c)
	}
	if c, _ := try(first); c != 401 {
		t.Error("a used code worked again")
	}
	if c, _ := try(second[:3] + " " + second[3:]); c != 200 {
		t.Error(c)
	}
	if c, _ := try(second); c != 401 {
		t.Error("a used code worked again")
	}
	if c, _ := try(on.Recovery[0]); c != 200 {
		t.Error(c)
	}
	if c, _ := try(on.Recovery[0]); c != 401 {
		t.Error("a used recovery code worked again")
	}
	if c := admin.do("POST", "/totp/disable", M{"password": "first-run-secret", "code": "111111"}, nil); c != 400 {
		t.Error(c)
	}
	if c := admin.do("POST", "/totp/disable", M{"password": "first-run-secret", "code": on.Recovery[1]}, nil); c != 200 {
		t.Error(c)
	}
	if _, c := login("admin", "first-run-secret"); c != 200 {
		t.Error(c)
	}

	// Required for everyone: nothing else works until it is set up.
	s.RequireTOTP = true
	if a, b := admin.do("GET", "/calls", nil, nil), admin.do("GET", "/me", nil, nil); a != 403 || b != 200 {
		t.Error(a, b)
	}
	s.RequireTOTP = false

	// An admin helps a user who lost the phone.
	admin.do("POST", "/users", M{"username": "nina", "password": "watching-the-calls", "role": "viewer", "customer_id": 1}, nil)
	nina, _ := login("nina", "watching-the-calls")
	nina.do("POST", "/totp/start", M{"password": "watching-the-calls"}, &st)
	key, _ = b32.DecodeString(st.Secret)
	nina.do("POST", "/totp/enable", M{"code": totpCode(key, time.Now().Unix()/30)}, nil)
	if _, c := login("nina", "watching-the-calls"); c != 401 {
		t.Error(c)
	}
	var us []User
	admin.do("GET", "/users", nil, &us)
	for _, u := range us {
		if u.Username == "nina" {
			if !u.TOTP || admin.do("PUT", fmt.Sprint("/users/", u.ID), M{"clear_totp": true}, nil) != 200 {
				t.Error("clear")
			}
		}
	}
	if _, c := login("nina", "watching-the-calls"); c != 200 {
		t.Error(c)
	}
}
