# The local network beside Tailscale

fleetd can serve its whole API on a private address of the local network, so that a device at
home or in the office reaches it without the detour through Tailscale. Nothing that gives a right
goes over it: no token, no password, no key, no change of access. Tailscale still says which
devices are whose; the local network only carries their requests.

```yaml
lan:
  listen: ":7879"        # or "192.168.1.10:7879"; absent: off
```

It needs `tailnet:`. fleetd refuses to start this part, and says why in its log, when the address
is not a private IPv4 address (10/8, 172.16/12, 192.168/16), or when it is all addresses and an
interface of the machine has a public one. The rest of fleetd starts as before. The file listener
(`host_files.lan_listen`) stays as it is.

## What is trusted

- **fleetd's key.** P-256, made on the first start and kept 0600 in the state folder
  (`lan-key.pem`). Its identity is the SHA-256 of its public key (SPKI, DER), so the certificate,
  which names nothing but the key, is made new on each start. A device learns the hash over
  Tailscale (`GET /v1/lan`) and takes no certificate that has another one.
- **The device's key.** Made on the device; its public half is given in over Tailscale by an admin
  device (`PUT /v1/lan/key {"key":"<base64 SPKI, P-256>"}`) and kept under that device's number,
  one key per device (`lan-devices.json`, 0600). `DELETE /v1/lan/key` takes it out.
- **Rights stay with Tailscale's device.** A key says only which device it is. Each request has the
  rights that the device's tag has now, through the same code as the Tailscale listener; only
  admin devices may use the local way. Tailscale is asked about the device at most every 30
  seconds: a device that is gone, tagged or another person's is refused at once and its key
  dropped. While Tailscale does not answer, the last proof counts for 7 days, kept across
  restarts.

## Routes

| Route | Who | What |
|---|---|---|
| `GET /v1/lan` | admin device, over Tailscale | `{"version":1,"addrs":["192.0.2.10:7879"],"key":"<hex>"}` |
| `PUT /v1/lan/key` | admin device, over Tailscale | gives the device's own key in |
| `DELETE /v1/lan/key` | admin device, over Tailscale | takes it out |
| `GET /v1/about` | | `"lan": 1` for an admin device over Tailscale when it is on |

Over the local network fleetd refuses `/v1/lan*`, changes of access, the install scripts and
downloads of builds. Terminals go over it only with `desk.terminals: true`
([FLEET-DESK-TERMINALS.md](FLEET-DESK-TERMINALS.md)).

## The listener

TLS 1.3 only, a client certificate is required, and its key must be given in: anything else breaks
off in the handshake, before a request is read. Handshakes are limited per address (4 at once, 60 a
minute), 64 at once in all, and 5 seconds each, so a flood from the network does not slow fleetd
on Tailscale or loopback. A request must name one of fleetd's local addresses as its host. An
answer to a refused request says `refused` and nothing else; nothing in an answer or the
certificate names the host.

## Limits

- A process under fleetd's own account can read fleetd's key file.
- A host without Tailscale has no trusted first exchange yet (pairing by QR code is a later step).
