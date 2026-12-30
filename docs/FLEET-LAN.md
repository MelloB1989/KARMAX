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
interface of the machine has a public one. A 100.64/10 address counts as private only on
Tailscale's own interface (`tailscale0`): elsewhere it is an ISP's carrier-grade NAT, which other
customers reach. The rest of fleetd starts as before. The file listener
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
  dropped. Only a running Tailscale that lists peers and not this device says it is gone. Tailscale
  not answering, stopped, logged out or listing no peer at all says nothing: the last proof counts
  for 7 days, kept across restarts, and no key is dropped. A proof dated more than a minute after
  now was written by a clock that was ahead: it counts as none, and the next proof replaces it.

## Routes

| Route | Who | What |
|---|---|---|
| `GET /v1/lan` | admin device, over Tailscale | `{"version":1,"addrs":["192.0.2.10:7879"],"key":"<hex>"}` |
| `PUT /v1/lan/key` | admin device, over Tailscale | gives the device's own key in |
| `DELETE /v1/lan/key` | admin device, over Tailscale | takes it out |
| `GET /v1/about` | | `"lan": 1` for an admin device over Tailscale when it is on |

Over the local network fleetd refuses `/v1/lan*`, `/v1/files/lan` (it hands out a token), changes
of access, the install scripts and downloads of builds. Terminals go over it only with `desk.terminals: true`
([FLEET-DESK-TERMINALS.md](FLEET-DESK-TERMINALS.md)).

Over the local network `GET /v1/about` also has `"device"`: fleetd's own Tailscale device id, so
that a client takes an address only when the host there is the saved host as Tailscale names it.

### A refusal that Tailscale would not give

Where the local way is refused but Tailscale would take the same request (a terminal while
`desk.terminals` is absent), the answer is `403` with a field that a client reads:

```json
{"error": "terminals over the local network are off (fleet.yaml desk.terminals: true opens them); ask over Tailscale", "use": "tailscale"}
```

Nothing was done. The client sends the same request once more over Tailscale, a `POST` and a body
too. The answer comes before the body is read (`Expect: 100-continue`), so even a paste can go
again. A `403` without `"use": "tailscale"` is the host's last word.

## fleetctl

- fleetctl has **one device key per saved host** (`lan-keys/<host>/lan-key.pem`, 0600, beside the
  saved hosts). A host knows only its own key. If one saved host names another's address and key,
  the other host does not know the key it is shown and breaks off the handshake. fleetctl also does not
  save a host key that another saved host already holds. It takes an address only when the host
  there names itself (`GET /v1/about` `device`) as Tailscale named the saved host.
- It dials only private IPv4 addresses (10/8, 172.16/12, 192.168/16), whatever the host names: no
  loopback, link-local, multicast or public address.
- A read whose answer does not begin within 15 seconds drops the address (plus the time the host
  holds it, for each GET route of fleetd that holds its answer: `timeout=` of `GET /v1/wait`, 30
  minutes by default; `wait=` of an approval, 5 minutes by default; `wait=` of the desk, a chat,
  the approvals' board and the notifications; 25 seconds for `GET /v1/watch`, 20 for
  `GET /v1/screens`, 90 for an extension's route; at most 30 minutes), and the next request picks
  again; the read then goes over Tailscale. A write keeps the caller's own timeout, as the host
  may take its time; one cut short fails and is not sent again. Each write to the connection must go within 15 seconds, so a
  paste to a silent address ends then. TCP keep-alive is 15 seconds.
- A key the host has forgotten (it proves its key and refuses this one) is given in again at
  the next contact over Tailscale, at most once in 10 minutes.

## The listener

TLS 1.3 only, a client certificate is required, and its key must be given in: anything else breaks
off in the handshake, before a request is read. Handshakes are limited per address (4 at once, 60 a
minute), 64 at once in all, and 5 seconds each, so a flood from the network does not slow fleetd
on Tailscale or loopback. A request must name one of fleetd's local addresses as its host. An
answer to a refused request says `refused` and nothing else; nothing in an answer or the
certificate names the host.

## Limits

- A process under fleetd's own account can read fleetd's key file.
- A device shared in, tagged or taken away is cut on the local network within 30 seconds, the
  most that fleetd waits before it asks Tailscale again (the spec allows it). Until then it may
  start a session.
- An older fleetctl rewrites the saved hosts without the `lan` record. After that, `fleetctl hosts
  lan <host> off` is forgotten, and the next contact gives the key in again.
- A browser that holds client certificates of its own may show a chooser when a page sends it to
  the local address (spec C3 test 12): fleetd's certificate request names no authority, as the
  device's key is self-signed and Go clients would not show it otherwise. Nothing passes the
  handshake but a key that was given in.
- A host without Tailscale has no trusted first exchange yet (pairing by QR code is a later step).
