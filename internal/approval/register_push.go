package approval

import (
	"context"

	"github.com/strazahq/straza/internal/store"
)

// replacedPushLine holds, per kind that keeps one route per device, the Info
// line a removed older registration writes. Every kind RegisterPush accepts
// is here. A phone holds one token or endpoint of a kind at a time, so an
// older one only collects failed sends, and a route registered with a
// stolen bearer replaces the phone's route of its kind instead of joining it.
var replacedPushLine = map[string]string{
	"apns":        "approval push: the device registered a new apns token, so its older apns registration was removed",
	"fcm":         "approval push: the device registered a new fcm token, so its older fcm registration was removed",
	"webpush":     "approval push: the device registered a new webpush endpoint, so its older webpush registration was removed",
	"unifiedpush": "approval push: the device registered a new unifiedpush endpoint, so its older unifiedpush registration was removed",
}

// storePush stores a validated registration. A registration of a kind in
// replacedPushLine replaces the device's other rows of its kind, and any
// other kind is added beside the rows the device already has.
func (s *Service) storePush(ctx context.Context, p store.ApproverPush) error {
	line, replaces := replacedPushLine[p.Kind]
	if !replaces {
		return s.st.Approvers().UpsertPush(ctx, p)
	}
	removed, err := s.st.Approvers().ReplacePush(ctx, p)
	if err != nil {
		return err
	}
	if removed > 0 {
		s.log.Info(line, "device", p.DeviceID, "kind", p.Kind, "removed", removed)
	}
	return nil
}
