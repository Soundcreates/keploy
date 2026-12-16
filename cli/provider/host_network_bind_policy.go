package provider

import (
	"os"
	"strings"

	"go.keploy.io/server/v3/config"
)

// applyHostNetworkEnv reads KEPLOY_HOST_NETWORK and KEPLOY_POD_IP from the
// environment so hooks and StartAgentServer share one bind-policy mechanism
// (without an extra CLI flag).
func applyHostNetworkEnv(cfg *config.Config) {
	if v := strings.TrimSpace(os.Getenv("KEPLOY_HOST_NETWORK")); v == "1" || strings.EqualFold(v, "true") {
		cfg.Agent.HostNetwork = true
	}
	if podIP := strings.TrimSpace(os.Getenv("KEPLOY_POD_IP")); podIP != "" {
		cfg.Agent.PodIP = podIP
	}
}
