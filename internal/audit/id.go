package audit

import "encoding/json"

// IDOf returns the CloudEvents id of an audit record: the top-level "id"
// member of its text. It returns "" when the text is not a JSON object, has
// no id, or has one that is not a string. The chain consumer files a record
// under this id and the comparison of events_outbox with audit_log looks it
// up, so both must read it here: two readers that differ on one text would
// call a chained record lost on every pass.
func IDOf(ce []byte) string {
	var env struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(ce, &env) != nil {
		return ""
	}
	return env.ID
}
