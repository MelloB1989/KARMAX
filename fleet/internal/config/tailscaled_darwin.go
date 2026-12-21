//go:build darwin

package config

// tailscaledSocket is the open-source tailscaled's LocalAPI on macOS. The
// Tailscale app (App Store or standalone) has no unix socket.
const tailscaledSocket = "/var/run/tailscaled.socket"
