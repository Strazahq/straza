// Package tokengrant reads a token endpoint's answer to one grant and holds
// the timing both token lanes use.
package tokengrant

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxAnswer caps what is read of a token answer. A token answer is a few
	// kilobytes, and the body is untrusted.
	MaxAnswer = 64 << 10
	// MaxLifetime caps how long an entry is kept, whatever lifetime the
	// provider names, so the arithmetic cannot overflow and a token that
	// lives for years is still fetched again within a day.
	MaxLifetime = 24 * time.Hour
	// FetchLimit bounds one token request. The refusal sentence names it.
	FetchLimit = 3 * time.Second
	// RenewWindow is how long before its expiry a served token starts its
	// renewal, so steady calls never wait on the provider.
	RenewWindow = 60 * time.Second
	// SweepEvery paces the removal of dead entries.
	SweepEvery = time.Minute
	// PauseMax bounds the pause after a refused or failed request, which
	// doubles up to it.
	PauseMax = 30 * time.Second
)

// Fault says what is wrong with a token answer, or OK.
type Fault int

// The faults, in the order Read checks them.
const (
	OK         Fault = iota // a Bearer token with a lifetime
	Unread                  // the body could not be read
	TooLarge                // the body is over MaxAnswer
	Redirect                // the status is 3xx
	Refused                 // the status is neither 3xx nor 200
	NotJSON                 // the body is not the JSON of RFC 6749
	NoToken                 // the JSON holds no access_token
	NotBearer               // token_type is not Bearer in any case
	NoLifetime              // expires_in is no number of 1 or more
)

// Answer is a token endpoint's answer as Read found it.
type Answer struct {
	Token    string
	Lifetime time.Duration // capped at MaxLifetime
	Fault    Fault
	Status   int
	Body     []byte // the capped body, set on Refused only, for the caller's own reading
	Err      error  // set on Unread only
}

// Read reads resp, an answer to one token grant. It reads at most
// MaxAnswer plus one byte of the body, whatever the body unpacks to, and
// checks in this order: the read, the size, a redirect, a status other than
// 200, then the JSON of RFC 6749 with an access token, the Bearer type and a
// lifetime of 1 second or more. The caller closes the body.
func Read(resp *http.Response) Answer {
	out := Answer{Status: resp.StatusCode}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxAnswer+1))
	if err != nil {
		out.Fault, out.Err = Unread, err
		return out
	}
	switch {
	case len(body) > MaxAnswer:
		out.Fault = TooLarge
		return out
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		out.Fault = Redirect
		return out
	case resp.StatusCode != http.StatusOK:
		out.Fault, out.Body = Refused, body
		return out
	}

	var ans struct {
		AccessToken string          `json:"access_token"`
		TokenType   string          `json:"token_type"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
	}
	err = json.Unmarshal(body, &ans)
	seconds := lifetimeOf(ans.ExpiresIn)
	switch {
	case err != nil:
		out.Fault = NotJSON
	case ans.AccessToken == "":
		out.Fault = NoToken
	case !strings.EqualFold(ans.TokenType, "Bearer"):
		out.Fault = NotBearer
	case !(seconds >= 1):
		out.Fault = NoLifetime
	default:
		out.Token = ans.AccessToken
		out.Lifetime = time.Duration(min(seconds, MaxLifetime.Seconds())) * time.Second
	}
	return out
}

// lifetimeOf reads expires_in: a JSON number, or a string that holds one,
// as some providers write it. Anything else answers 0, and what is not a
// number answers NaN, which Read refuses as no lifetime.
func lifetimeOf(raw json.RawMessage) float64 {
	var n float64
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return 0
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0
	}
	return n
}

// Pause is how long a key stays quiet after its n-th consecutive failure: 1
// second, doubling up to PauseMax.
func Pause(n int) time.Duration {
	const pauseFirst = time.Second
	d := pauseFirst
	for ; n > 1 && d < PauseMax; n-- {
		d *= 2
	}
	return min(d, PauseMax)
}
