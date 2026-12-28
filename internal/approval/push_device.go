package approval

import (
	"context"
	"time"
)

// AnnounceDevice rings every phone of userID that can confirm the new
// device deviceID, which waits until until. It returns at once and sends
// best effort, as every approval push does. The phones also find the device
// at their next poll.
func (s *Service) AnnounceDevice(deviceID, userID string, until time.Time) {
	if s.push != nil {
		go s.push.deviceRequest(deviceID, userID, until) // #nosec G118 -- best-effort; sender logs + records
	}
}

// deviceRequest sends the push of a new device to each route of each phone
// that can confirm it. It carries the kind decide, which the hosted relay
// takes, and the id of the new device, whose prefix tells it from an
// approval. A browser gets none, because it cannot allow a device.
func (p *pushDelivery) deviceRequest(deviceID, userID string, until time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	devs, err := p.st.Approvers().ListDevices(ctx, userID)
	if err != nil {
		p.log.Warn("approval push decide: list targets failed", "id", deviceID, "err", err)
		return
	}
	phones := map[string]bool{}
	for _, d := range devs {
		if d.UserID == userID && CanConfirm(d.ApproverDevice) {
			phones[d.ID] = true
		}
	}
	targets, err := p.st.Approvers().ListPushTargets(ctx)
	if err != nil {
		p.log.Warn("approval push decide: list targets failed", "id", deviceID, "err", err)
		return
	}
	routes := 0
	for _, reg := range targets {
		if phones[reg.DeviceID] {
			routes++
			p.transport(reg, pushKindDecide, deviceID, until)
		}
	}
	p.log.Info("approval push decide: announced", "id", deviceID, "trigger", "device", "user", userID, "phones", len(phones), "routes", routes)
}
