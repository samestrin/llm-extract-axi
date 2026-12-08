package fetch

import "strings"

// redactCreds masks any user:pass inside a URL embedded in s, so an error or
// log line never carries proxy credentials. It works on the string, not
// url.Parse, because the URLs that leak into errors can be exactly the ones
// url.Parse rejects (a control character in the password). Only the password
// is masked; the username, host and port stay visible so an error can still
// name which proxy failed.
func redactCreds(s string) string {
	var b strings.Builder
	i := 0
	for i < len(s) {
		j := strings.Index(s[i:], "://")
		if j < 0 {
			b.WriteString(s[i:])
			break
		}
		j += i
		b.WriteString(s[i : j+3])
		// The authority runs to the first delimiter of the URL or of the
		// message around it.
		k := j + 3
		end := len(s)
		for p := k; p < end; p++ {
			if c := s[p]; c == '/' || c == '?' || c == '#' || c == '"' || c == ' ' {
				end = p
				break
			}
		}
		authority := s[k:end]
		if at := strings.LastIndexByte(authority, '@'); at > 0 {
			userinfo := authority[:at]
			masked := "***"
			// user:pass keeps the username and masks the password; a bare
			// username is masked whole, because it is still part of a
			// credential pair.
			if c := strings.IndexByte(userinfo, ':'); c >= 0 {
				masked = userinfo[:c] + ":***"
			}
			b.WriteString(masked + "@" + authority[at+1:])
		} else {
			b.WriteString(authority)
		}
		i = end
	}
	return b.String()
}

// redactErr returns err with any credential-bearing URL in its message
// masked. The original stays wrapped for errors.Is, so sentinel checks
// (ErrChallenge, ErrTooLarge) keep working; only the printed text is cleaned.
func (f *Fetcher) redactErr(err error) error {
	if err == nil {
		return nil
	}
	msg := redactCreds(err.Error())
	if msg == err.Error() {
		return err
	}
	return &redactedError{msg: msg, err: err}
}

// redactedError prints a credential-free message and keeps the wrapped error.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }
