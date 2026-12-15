package manager

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// TestRestRuntimeRefusesItsOwnHost runs the address table of the remote
// kind's dial guard on a rest runtime: a base URL of a class a request from
// strazad should not reach is refused before a packet leaves, with the
// remote kind's sentence, and the loopback allowance lifts the loopback
// class alone.
func TestRestRuntimeRefusesItsOwnHost(t *testing.T) {
	t.Parallel()
	const linkLocalWords = "a link-local address on strazad's own network link. An administrator publishes an address other machines can reach."
	ownHost := "Straza does not dial localhost for the server far because it is a name for strazad's own host, as localhost and every name under .localhost are. " +
		"An administrator publishes an address other machines can reach, or sets apps.allowLoopbackUpstreams when strazad runs beside the server on purpose."
	rows := []struct {
		base  string
		allow bool
		want  string
	}{
		{"http://127.0.0.1:9", false, "Straza does not dial 127.0.0.1 for the server far because it is " + loopbackWords},
		{"http://[::1]:9", false, "Straza does not dial ::1 for the server far because it is " + loopbackWords},
		{"http://localhost:9", false, ownHost},
		{"https://[fe80::1]:9", true, "Straza does not dial fe80::1 for the server far because it is " + linkLocalWords},
		{"https://169.254.169.254", true, "Straza does not dial 169.254.169.254 for the server far because it is " + metadataWords},
		{"https://[fd00:ec2::254]", true, "Straza does not dial fd00:ec2::254 for the server far because it is " + metadataWords},
		{"https://2852039166", true, "Straza does not dial 2852039166 for the server far because it resolves to 169.254.169.254, " + metadataWords},
	}
	for _, row := range rows {
		t.Run(row.base, func(t *testing.T) {
			t.Parallel()
			rt := NewRestRuntime("far", RestSpec{BaseURL: row.base, Tools: []RestTool{restTool("items_get", "read", "GET", "/items")}}, nil, nil)
			rt.AllowLoopback = row.allow
			if err := rt.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(rt.Stop)
			res, err := rt.Call(context.Background(), CallInput{Tool: "items_get", Session: "ses-1"})
			if err == nil || err.Error() != row.want || !errors.Is(err, ErrDialRefused) || res != nil {
				t.Errorf("Call = %v, %v\nwant %q matching ErrDialRefused", restTexts(res), err, row.want)
			}
		})
	}
}

// TestRestRuntimeDialHook pins that both transports of a rest runtime dial
// through the shared hook, which classes every address a name resolves to,
// so a name that resolves to a refused address is refused after resolution.
func TestRestRuntimeDialHook(t *testing.T) {
	t.Parallel()
	rt := NewRestRuntime("far", RestSpec{BaseURL: "https://api.example.com"}, nil, nil)
	if err := rt.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Stop)
	for i, tr := range []*http.Transport{rt.transport, rt.once} {
		_, err := tr.DialContext(context.Background(), "tcp", "localhost:9")
		refusal := refusalOf(err)
		if refusal == nil || !strings.HasPrefix(refusal.Error(), "Straza does not dial localhost for the server far because it resolves to ") ||
			!strings.HasSuffix(refusal.Error(), loopbackWords) {
			t.Errorf("transport %d dialing localhost: err = %v, want the refusal of the address it resolves to", i, err)
		}
		_, err = tr.DialContext(context.Background(), "tcp", "169.254.169.254:9")
		want := "Straza does not dial 169.254.169.254 for the server far because it is " + metadataWords
		if refusal := refusalOf(err); refusal == nil || refusal.Error() != want {
			t.Errorf("transport %d dialing the metadata address: err = %v\nwant %q", i, err, want)
		}
	}
}
