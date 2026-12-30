package fleetapi

// The local network (docs/FLEET-LAN.md): the whole API over TLS 1.3 on a
// private address, beside Tailscale. fleetd's certificate is proven by the
// hash of its public key, learnt over Tailscale (LANInfo.Key); the device by
// the key it gave in over Tailscale (LANKey), shown in each handshake. No
// token goes over it.
const (
	// PathLAN: GET is LANInfo, for an admin device over Tailscale.
	PathLAN = "/v1/lan"
	// PathLANKey: PUT LANKey gives the calling device's key in, DELETE takes
	// it out; over Tailscale, by an admin device, for its own device only.
	PathLANKey = "/v1/lan/key"
	// LANVersion is LANInfo.Version.
	LANVersion = 1
)

// LANInfo is GET PathLAN: where the host listens on its local networks, and
// the hex SHA-256 of its public key (SPKI, DER), which its certificate must
// have on every local connection.
type LANInfo struct {
	Version int      `json:"version"`
	Addrs   []string `json:"addrs"`
	Key     string   `json:"key"`
}

// LANKey is PUT PathLANKey: the device's public key, a P-256 SPKI in DER,
// standard base64.
type LANKey struct {
	Key string `json:"key"`
}

// LANKeyGiven is the answer to PUT PathLANKey: the hex SHA-256 of the key
// that is now the device's.
type LANKeyGiven struct {
	Key string `json:"key"`
}

// Refusal is an error answer that says what a client may do about it.
type Refusal struct {
	Error string `json:"error"`
	// Use is UseTailscale on a 403 of the local network that Tailscale would
	// not give (a terminal while desk.terminals is not true): nothing was
	// done, so the same request goes again over Tailscale.
	Use string `json:"use,omitempty"`
}

// UseTailscale is Refusal.Use: ask the same over Tailscale.
const UseTailscale = "tailscale"
