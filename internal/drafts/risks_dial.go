package drafts

// dialNote appends what strazad does with a host class its dial guard
// refuses, so the risk sentence says whether the server would answer.
// loopback is apps.allowLoopbackUpstreams, which lifts the loopback class
// alone.
func dialNote(class string, loopback bool) string {
	switch {
	case class == hostUnspecified, class == hostLinkLocal, class == hostMetadata:
		return " Straza does not dial such an address, so the server would stay degraded until its address changes."
	case class == hostLoopback && loopback:
		return " This deployment lets Straza dial a loopback address, because apps.allowLoopbackUpstreams is set."
	case class == hostLoopback:
		return " Straza does not dial a loopback address here, because apps.allowLoopbackUpstreams is not set, so every call to the server would fail."
	}
	return ""
}

// tokenDialNote is dialNote for a token address: at a host class strazad
// does not dial, the server gets no token.
func tokenDialNote(class string, loopback bool) string {
	switch {
	case class == hostUnspecified, class == hostLinkLocal, class == hostMetadata:
		return " Straza does not dial such an address, so the server would get no token until its token address changes."
	case class == hostLoopback && !loopback:
		return " Straza does not dial a loopback address here, because apps.allowLoopbackUpstreams is not set, so the server would get no token."
	}
	return dialNote(class, loopback)
}
