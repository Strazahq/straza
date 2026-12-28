package approval

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// cardTexts is every text of a Slack card by the place it stands in.
type cardTexts struct{ fields, sections []string }

// textsOf reads the texts of the blocks in raw, a JSON list of them.
func textsOf(t *testing.T, raw []byte) cardTexts {
	t.Helper()
	type text struct {
		Text string `json:"text"`
	}
	var blocks []struct {
		Type   string `json:"type"`
		Text   text   `json:"text"`
		Fields []text `json:"fields"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		t.Fatalf("the blocks are no JSON: %v", err)
	}
	var out cardTexts
	for _, b := range blocks {
		for _, f := range b.Fields {
			out.fields = append(out.fields, f.Text)
		}
		if b.Type == "section" && b.Text.Text != "" {
			out.sections = append(out.sections, b.Text.Text)
		}
	}
	return out
}

// TestSlackCardStaysWithinSlacksLimits pins the length of what an agent
// writes on a card and on its update after a decision. Slack refuses a card
// with a field over 2,000 characters or a section over 3,000, so nobody would
// hear of the request. A text that fits stands whole, and a longer one ends
// in the words that say where the rest is, never inside an escaped character.
func TestSlackCardStaysWithinSlacksLimits(t *testing.T) {
	t.Parallel()
	const (
		action = "*Action:*\n"
		who    = "*Requester:*\n"
		reason = "*Agent's stated reason (unverified):*\n"
		cut    = "… Read the rest in the console."
	)
	fits := func(label string, limit int) string { return strings.Repeat("x", limit-len(label)) }
	brokenEscape := regexp.MustCompile(`&(?:a|am|amp|l|lt|g|gt)?(?:[^a-z;]|$)`)
	rows := []struct {
		name, summary, justification, username string
		// cutSummary and cutReason say that the text is cut.
		cutSummary, cutReason bool
	}{
		{name: "short texts", summary: "net.fetch: https://a.example/?a=1&b=<2>", justification: "read the page", username: "nova"},
		{name: "texts at the limit", summary: fits(action, 2000), justification: fits(reason, 3000), username: "nova"},
		{name: "texts one character over the limit", summary: fits(action, 2000) + "x", justification: fits(reason, 3000) + "x", username: "nova", cutSummary: true, cutReason: true},
		{name: "4 KiB of plain text", summary: strings.Repeat("x", 4096), justification: strings.Repeat("y", 4096), username: "nova", cutSummary: true, cutReason: true},
		{name: "4 KiB of characters that Slack's escaping grows", summary: strings.Repeat("&<", 2048), justification: strings.Repeat("<&>", 1365), username: "nova", cutSummary: true, cutReason: true},
		{name: "an address that only its escaping takes over the limit", summary: "net.fetch: https://a.example/?" + strings.Repeat("a=1&", 300), justification: "read", username: "nova", cutSummary: true},
		{name: "characters of three bytes", summary: strings.Repeat("日", 1365), justification: strings.Repeat("日", 1365), username: "nova"},
		{name: "a long name", summary: "shell.exec: ls", justification: "look", username: strings.Repeat("&", 600)},
	}
	// Each place of a cut inside an escape: the padding moves it.
	for _, pad := range []string{"", "x", "xx", "xxx", "xxxx"} {
		rows = append(rows, struct {
			name, summary, justification, username string
			cutSummary, cutReason                  bool
		}{name: "a cut " + pad + " into an escape", summary: pad + strings.Repeat("&", 2000), justification: pad + strings.Repeat("&", 2000), username: "nova", cutSummary: true, cutReason: true})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			h := newHarness(t)
			var update struct {
				Blocks json.RawMessage `json:"blocks"`
			}
			slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&update)
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			t.Cleanup(slack.Close)
			sc := attachSlack(t, h, slack.URL, "kim@x.io", true)
			sc.includeJustification = true
			at := time.Now()
			rec := Record{ID: "a1", Username: row.username, Summary: row.summary, Justification: row.justification, State: StateApproved,
				ExpiresAt: at.Add(time.Minute), DecidedAt: &at, ChannelRefs: map[string]string{"slack_ts": "1.2", "slack_channel": "C1"}}
			raw, err := json.Marshal(sc.requestBlocks(rec))
			if err != nil {
				t.Fatal(err)
			}
			sc.reconcile(rec)

			card, updated := textsOf(t, raw), textsOf(t, update.Blocks)
			if len(card.fields) != 2 || len(card.sections) != 1 || len(updated.fields) != 2 {
				t.Fatalf("the card holds %d fields and %d sections, and its update %d fields, want 2, 1 and 2", len(card.fields), len(card.sections), len(updated.fields))
			}
			check := func(place, text, label, whole string, limit int, isCut bool) {
				t.Helper()
				if n := utf8.RuneCountInString(text); n > limit {
					t.Errorf("%s holds %d characters, over %d", place, n, limit)
				}
				body, ok := strings.CutPrefix(text, label)
				if !ok {
					t.Errorf("%s lost its label: %.60q", place, text)
				}
				if !isCut {
					if body != slackEscape(whole) {
						t.Errorf("%s = %.80q, want the whole text", place, body)
					}
					return
				}
				kept, ok := strings.CutSuffix(body, cut)
				if !ok || !strings.HasPrefix(slackEscape(whole), kept) {
					t.Errorf("%s does not end in %q behind the start of the text: %q", place, cut, body[max(0, len(body)-60):])
				}
				if n := utf8.RuneCountInString(text); n < limit-5 {
					t.Errorf("%s holds %d characters, and %d fit", place, n, limit)
				}
				if at := brokenEscape.FindStringIndex(kept); at != nil {
					t.Errorf("%s ends inside an escaped character: %q", place, kept[max(0, len(kept)-20):])
				}
			}
			longName := utf8.RuneCountInString(slackEscape(row.username)) > 2000-len(who)
			for place, texts := range map[string]cardTexts{"the card": card, "the update": updated} {
				check(place+"'s requester", texts.fields[0], who, row.username, 2000, longName)
				check(place+"'s action", texts.fields[1], action, row.summary, 2000, row.cutSummary)
			}
			check("the reason", card.sections[0], reason, row.justification, 3000, row.cutReason)
		})
	}
}
