package filesend

import "testing"

// TestCovers pins which types a wildcard of their kind takes whole, and
// holds each answer against TypeOf over a file of every type that strazad
// can read: what the wildcard covers, it never refuses, and what it does not
// cover, it refuses at least one file of.
func TestCovers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		wild, typ string
		want      bool
	}{
		{"image/*", "image/png", true},
		{"image/*", "image/vnd.microsoft.icon", true},
		{"text/*", "text/csv", true},
		{"text/*", "application/json", true},
		{"application/*", "application/pdf", true},
		{"application/*", "application/zip", true},
		{"application/*", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", true},
		{"application/*", "application/x-unread", true}, // it shows as application/octet-stream
		{"image/*", "image/svg+xml", false},             // a text
		{"image/*", "image/heic", false},                // bytes that show as nothing
		{"application/*", "application/json", false},    // a text
		{"application/*", "application/vnd.api+json", false},
		{"video/*", "video/mp4", false}, // read in part
		{"audio/*", "audio/mp4", false}, // shows as video/mp4
		{"audio/*", "audio/ogg", false}, // shows as application/ogg
		{"model/*", "model/3mf", false}, // a zip file
		{"image/*", "application/pdf", false},
		{"image/*", "imagex/png", false},
		{"image/png", "image/png", false}, // no wildcard
		{"image/*", "image/*", false},     // no type
		{"image/*", "", false},
	} {
		got := Covers(row.wild, row.typ)
		if got != row.want {
			t.Errorf("Covers(%q, %q) = %v", row.wild, row.typ, got)
		}
		refused := false
		for shows, head := range samples {
			_, wild := TypeOf([]string{row.wild}, []byte(head))
			if Fits(row.typ, []byte(head)) && !wild {
				refused = true
				if row.want {
					t.Errorf("%s refuses a file of the type %s that shows as %s", row.wild, row.typ, shows)
				}
			}
		}
		if typeRe.MatchString(row.typ) && row.wild != row.typ && !row.want && !refused {
			t.Errorf("%s refuses no file of the type %s", row.wild, row.typ)
		}
	}
	// Covers asks about every type that a file can show.
	for shows := range samples {
		if !showable[shows] {
			t.Errorf("a file can show %s, and Covers does not ask about it", shows)
		}
	}
	if len(showable) != len(samples) {
		t.Errorf("Covers asks about %d types, and the samples are of %d", len(showable), len(samples))
	}
}
