//go:build !darwin

package config

// tailscaledSocket is tailscaled's LocalAPI.
const tailscaledSocket = "/var/run/tailscale/tailscaled.sock"
