package store

import (
	"context"
	"maps"
	"testing"
)

// TestSettingsListPrefix pins which keys ListPrefix answers: the ones that
// begin with the prefix as it is written, with their values, and no key that
// only holds it further on, differs in case or fits it as a LIKE pattern.
func TestSettingsListPrefix(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		for key, value := range map[string]string{
			"test.a.one": "1", "test.a.two": "2", "test.a.": "3", "test.a": "4", "test.ab": "5",
			"Test.a.three": "6", "x.test.a.four": "7", "test_a.five": "8", "test%six": "9",
		} {
			if err := s.Settings().Set(ctx, key, value); err != nil {
				t.Fatal(err)
			}
		}
		for _, tc := range []struct {
			prefix string
			want   map[string]string
		}{
			{"test.a.", map[string]string{"test.a.one": "1", "test.a.two": "2", "test.a.": "3"}},
			{"test_", map[string]string{"test_a.five": "8"}},
			{"test%", map[string]string{"test%six": "9"}},
			{"test.none.", map[string]string{}},
		} {
			got, err := s.Settings().ListPrefix(ctx, tc.prefix)
			if err != nil {
				t.Fatalf("ListPrefix(%q): %v", tc.prefix, err)
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("ListPrefix(%q) = %v, want %v", tc.prefix, got, tc.want)
			}
		}
	})
}
