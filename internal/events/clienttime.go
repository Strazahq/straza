package events

import "time"

// ClientAhead bounds how far the time in a client's record may lie after the
// time strazad took the record, which is how fast the clock of a client can
// be.
const ClientAhead = time.Hour

// ClientTime answers when the event of a client's record happened: own, the
// time that the client wrote, or took, the time strazad took the record,
// when own cannot be right. A time in the future would outlive the retention
// and stand first in every list, and a year that JSON or sqlite cannot hold
// would fail whoever reads it, so own lies in 1970 or later. An old time
// stays, because the retention goes by the age of what was said and not by
// when a laptop came back to send it.
func ClientTime(own, took time.Time) time.Time {
	if own.Before(time.Unix(0, 0)) || own.After(took.Add(ClientAhead)) {
		return took.UTC()
	}
	return own.UTC()
}
