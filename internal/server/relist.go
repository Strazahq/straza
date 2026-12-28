package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"

	"github.com/strazahq/straza/internal/policy"
)

// relistSubject is the core-NATS subject on which one server tells the
// others that a user's tools changed (spec/events section 5.2). No
// client subscribes to it.
const relistSubject = "straza.gateway.relist"

// relistMsg is the payload of relistSubject: the session that was settled,
// the gateway of the server that sent it, the id of the session's user, and
// the view (toolView) the session has now. A server from before User and View
// sends neither, and then only the session's own streams are told.
type relistMsg struct {
	Session string `json:"session"`
	From    string `json:"from"`
	User    string `json:"user,omitempty"`
	View    string `json:"view,omitempty"`
	// Started marks the start of the session, which changes nothing for the
	// user's other windows.
	Started bool `json:"started,omitempty"`
}

// toolView is a short hash of what decides the tools sub sees and is the
// same for every session of its user, so two sessions of one user differ in
// it only when something changed between them.
func toolView(sub policy.Subject) string {
	roles := slices.Clone(sub.Roles)
	slices.Sort(roles)
	sum := sha256.Sum256([]byte(strings.Join(append(roles, sub.UserType, sub.AgencyMode, sub.SwarmID, sub.SponsorID), "\x00")))
	return hex.EncodeToString(sum[:16])
}

// openGateway makes this server's gateway and subscribes it to the relist
// messages of the other servers. A failed subscribe is logged and nothing
// more: a session whose stream is on this server then hears of a change
// another server saw at its client's own next listing.
func (a *App) openGateway(log *slog.Logger) *gateway {
	g := newGateway()
	if _, err := a.bus.SubscribeCore(relistSubject, g.hearRelist); err != nil {
		log.Warn("this server does not hear when another server changes a session's tools, so such a session sees its new tools up to 11 minutes late. "+
			"Check that NATS is reachable, then restart strazad", "err", err)
	}
	return g
}

// relist tells the clients of the session's user to list their tools again,
// on every server. A client's notice stream and its renewals are separate
// connections, so behind a load balancer the server that settles a role
// change is often not the one that holds the stream. The message is best
// effort: a client that misses it lists again by itself every 10 to 11
// minutes, and each call is decided on the current roles in any case.
func (a *App) relist(m relistMsg) {
	m.From = a.gateway.id
	a.gateway.relistHere(m)
	payload, err := json.Marshal(m)
	if err == nil {
		err = a.bus.PublishCore(relistSubject, payload)
	}
	if err != nil {
		a.log.Warn("the other servers could not be told that a session's tools changed, so its client may see them up to 11 minutes late",
			"session", m.Session, "err", err)
	}
}

// relistHere drops the session's catalog overlay and nudges the streams
// this server holds for its user.
func (g *gateway) relistHere(m relistMsg) {
	g.dropOverlay(m.Session)
	g.streams.notifyUser(m, listChangedNotification)
}

// hearRelist applies one message of relistSubject. This server's own
// message comes back to it and is skipped, because relist told its streams
// already.
func (g *gateway) hearRelist(_ string, data []byte) {
	var m relistMsg
	if json.Unmarshal(data, &m) != nil || m.Session == "" || m.From == g.id {
		return
	}
	g.relistHere(m)
}
