package server

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/strazahq/straza/internal/jsonlimit"
)

// readWithin reads the whole request body rb under the byte cap bodyCap
// put on it, server.maxBodyBytes, and then scans it with jsonlimit.Scan
// against maxValues and maxDepth, before anything is decoded from it. It
// answers the body, "" and its count of values when the body is within
// every limit, or the limit it passed: "bytes" with the cap in capBytes,
// "values" or "depth". A body that failed to read for another reason
// answers nil and "", so the caller's decode refuses it as it refuses a
// malformed body.
func readWithin(rb io.Reader, maxValues, maxDepth int) (body []byte, over string, capBytes int64, values int) {
	body, err := io.ReadAll(rb)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, "bytes", tooLarge.Limit, 0
	case err != nil:
		return nil, "", 0, 0
	}
	limit, values := jsonlimit.ScanCount(body, maxValues, maxDepth)
	return body, limit.String(), 0, values
}

// thousands writes n with a comma between each group of three digits, as
// the sentences of the limits print their numbers.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
