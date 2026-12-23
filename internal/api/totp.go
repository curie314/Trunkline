package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"rsc.io/qr"

	"trunkline/internal/engine"
	"trunkline/internal/store"
)

// A second sign-in step with codes from an authenticator app (RFC 6238, the
// variant every app supports: SHA-1, 30 seconds, 6 digits).

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func totpCode(secret []byte, step int64) string {
	var c [8]byte
	binary.BigEndian.PutUint64(c[:], uint64(step))
	m := hmac.New(sha1.New, secret)
	m.Write(c[:])
	h := m.Sum(nil)
	o := h[len(h)-1] & 15
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(h[o:])&0x7fffffff%1000000)
}

// totpStep returns the time step a code belongs to, or 0. One step either way
// allows for a phone clock that is a little off.
func totpStep(secret, code string, now time.Time) int64 {
	key, err := b32.DecodeString(secret)
	if err != nil || len(key) == 0 {
		return 0
	}
	at, found := now.Unix()/30, int64(0)
	for s := at - 1; s <= at+1; s++ {
		if subtle.ConstantTimeCompare([]byte(totpCode(key, s)), []byte(code)) == 1 {
			found = s
		}
	}
	return found
}

func cleanCode(c string) string {
	return strings.ToLower(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(c)))
}

// checkCode accepts an app code or a recovery code, each only once.
func (s *Server) checkCode(user int64, secret, code string) (ok, recovery bool, err error) {
	code = cleanCode(code)
	if step := totpStep(secret, code, time.Now()); step > 0 {
		res, err := s.DB.Exec(`UPDATE users SET totp_last=? WHERE id=? AND totp_last<?`, step, user, step)
		if err != nil {
			return false, false, err
		}
		n, _ := res.RowsAffected()
		return n == 1, false, nil
	}
	if len(code) != recoveryLen {
		return false, false, nil
	}
	res, err := s.DB.Exec(`DELETE FROM recovery_codes WHERE user_id=? AND code_hash=?`, user, engine.HashKey(code))
	if err != nil {
		return false, false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, n == 1, nil
}

const recoveryLen = 12

func recoveryCodes() []string {
	l := make([]string, 8)
	for i := range l {
		b := make([]byte, 8)
		rand.Read(b)
		c := strings.ToLower(b32.EncodeToString(b))[:recoveryLen]
		l[i] = c[:4] + "-" + c[4:8] + "-" + c[8:]
	}
	return l
}

// confirm asks for the password again before the second step is changed.
func (s *Server) confirm(u *User, password string) error {
	tries := limit{"pw:" + u.Username, 10}
	if !s.logins.take(tries) {
		return errTries
	}
	var hash string
	if err := s.DB.QueryRow(`SELECT pass_hash FROM users WHERE id=?`, u.ID).Scan(&hash); err != nil {
		return err
	}
	if !checkPassword(hash, password) {
		return bad("The password is wrong.")
	}
	s.logins.undo(tries)
	return nil
}

func (s *Server) totpStart(w http.ResponseWriter, r *http.Request, u *User) error {
	var in struct{ Password string }
	if err := decode(r, &in); err != nil {
		return err
	}
	if u.TOTP {
		return bad("The phone code is already on.")
	}
	if err := s.confirm(u, in.Password); err != nil {
		return err
	}
	b := make([]byte, 20)
	rand.Read(b)
	secret := b32.EncodeToString(b)
	if _, err := s.DB.Exec(`UPDATE users SET totp_new=? WHERE id=?`, secret, u.ID); err != nil {
		return err
	}
	uri := "otpauth://totp/" + url.PathEscape("Trunkline:"+u.Username) + "?" + url.Values{"secret": {secret}, "issuer": {"Trunkline"}}.Encode()
	code, err := qr.Encode(uri, qr.M)
	if err != nil {
		return err
	}
	var p strings.Builder
	for y := range code.Size {
		for x := range code.Size {
			if code.Black(x, y) {
				fmt.Fprintf(&p, "M%d %dh1v1h-1z", x, y)
			}
		}
	}
	return reply(w, map[string]any{"secret": secret, "uri": uri, "size": code.Size, "path": p.String()})
}

func (s *Server) totpEnable(w http.ResponseWriter, r *http.Request, u *User) error {
	var in struct{ Code string }
	if err := decode(r, &in); err != nil {
		return err
	}
	tries := limit{"code:" + u.Username, 10}
	if !s.logins.take(tries) {
		return errTries
	}
	var secret string
	if err := s.DB.QueryRow(`SELECT totp_new FROM users WHERE id=? AND totp_secret=''`, u.ID).Scan(&secret); err != nil || secret == "" {
		return bad("Start again to get a new QR code.")
	}
	step := totpStep(secret, cleanCode(in.Code), time.Now())
	if step == 0 {
		return bad("This code is not right. Check that the clock of your phone is set automatically, and use the newest code.")
	}
	s.logins.undo(tries)
	codes := recoveryCodes()
	c, _ := r.Cookie(cookieName)
	err := s.DB.Tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE users SET totp_secret=totp_new, totp_new='', totp_last=? WHERE id=?`, step, u.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM recovery_codes WHERE user_id=?`, u.ID); err != nil {
			return err
		}
		for _, x := range codes {
			if _, err := tx.Exec(`INSERT INTO recovery_codes(user_id,code_hash) VALUES(?,?)`, u.ID, engine.HashKey(cleanCode(x))); err != nil {
				return err
			}
		}
		// Sessions from before the second step end here.
		_, err := tx.Exec(`DELETE FROM sessions WHERE user_id=? AND token_hash<>?`, u.ID, engine.HashKey(c.Value))
		return err
	})
	if err != nil {
		return err
	}
	if err := s.record(r, u.Username, "Turned on phone code", ""); err != nil {
		return err
	}
	return reply(w, map[string]any{"recovery": codes})
}

func (s *Server) totpDisable(w http.ResponseWriter, r *http.Request, u *User) error {
	var in struct{ Password, Code string }
	if err := decode(r, &in); err != nil {
		return err
	}
	if err := s.confirm(u, in.Password); err != nil {
		return err
	}
	var secret string
	if err := s.DB.QueryRow(`SELECT totp_secret FROM users WHERE id=?`, u.ID).Scan(&secret); err != nil {
		return err
	}
	tries := limit{"code:" + u.Username, 10}
	if !s.logins.take(tries) {
		return errTries
	}
	if ok, _, err := s.checkCode(u.ID, secret, in.Code); err != nil {
		return err
	} else if !ok {
		return bad("The code is wrong or was already used. Wait for the next one.")
	}
	s.logins.undo(tries)
	if err := ClearTOTP(s.DB, u.ID); err != nil {
		return err
	}
	if err := s.record(r, u.Username, "Turned off phone code", ""); err != nil {
		return err
	}
	return ok(w)
}

// ClearTOTP turns the second step off, for a lost phone.
func ClearTOTP(db *store.Store, user int64) error {
	return db.Tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE users SET totp_secret='', totp_new='', totp_last=0 WHERE id=?`, user); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM recovery_codes WHERE user_id=?`, user)
		return err
	})
}
