package logging

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/config"
)

// TestPodAttribute pins that every line names its pod on Kubernetes, the
// lines of a derived logger too, and that no line names one anywhere else.
func TestPodAttribute(t *testing.T) {
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, service string
		want          any
	}{
		{"on Kubernetes", "10.96.0.1", host},
		{"anywhere else", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KUBERNETES_SERVICE_HOST", tc.service)
			var buf bytes.Buffer
			log := New(config.Log{Level: "info", Format: "json"}, &buf)
			log.Info("one")
			log.With("correlation_id", "c1").Warn("two")
			lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
			if len(lines) != 2 {
				t.Fatalf("lines = %q, want two", lines)
			}
			for _, line := range lines {
				var rec map[string]any
				if err := json.Unmarshal([]byte(line), &rec); err != nil {
					t.Fatal(err)
				}
				if rec["pod"] != tc.want {
					t.Errorf("pod = %v, want %v in %s", rec["pod"], tc.want, line)
				}
			}
			buf.Reset()
			New(config.Log{Level: "info", Format: "text"}, &buf).Info("three")
			if got := strings.Contains(buf.String(), " pod="+host); got != (tc.want != nil) {
				t.Errorf("text line names the pod = %v: %s", got, buf.String())
			}
		})
	}
}
