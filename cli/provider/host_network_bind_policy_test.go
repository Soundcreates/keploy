package provider

import (
	"context"
	"testing"

	"github.com/spf13/viper"
	"go.keploy.io/server/v3/config"
	"go.keploy.io/server/v3/pkg/provenswitch"
)

func TestValidateFlagsAppliesHostNetworkAndPodIPEnv(t *testing.T) {
	t.Cleanup(viper.Reset)
	t.Setenv(provenswitch.Env, "")
	t.Setenv("KEPLOY_HOST_NETWORK", "1")
	t.Setenv("KEPLOY_POD_IP", "10.244.1.9")

	viper.Reset()
	cfg := config.New()
	cmd, logger := newAgentCmdForTest(t, cfg)
	if cmd.Flags().Lookup("host-network") != nil {
		t.Fatal("agent command must not expose a separate --host-network flag; KEPLOY_HOST_NETWORK env is the single mechanism")
	}
	c := NewCmdConfigurator(logger, cfg)
	if err := c.PreProcessFlags(cmd); err != nil {
		t.Fatalf("PreProcessFlags: %v", err)
	}
	if err := c.ValidateFlags(context.Background(), cmd); err != nil {
		t.Fatalf("ValidateFlags: %v", err)
	}
	if !cfg.Agent.HostNetwork {
		t.Fatalf("cfg.Agent.HostNetwork = false, want true via ValidateFlags")
	}
	if cfg.Agent.PodIP != "10.244.1.9" {
		t.Fatalf("cfg.Agent.PodIP = %q, want 10.244.1.9 via ValidateFlags", cfg.Agent.PodIP)
	}
}

func TestApplyHostNetworkEnv(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     string
		wantSet bool
	}{
		{"env_1", "1", true},
		{"env_true", "true", true},
		{"env_TRUE", "TRUE", true},
		{"env_0", "0", false},
		{"env_false", "false", false},
		{"env_unset", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KEPLOY_HOST_NETWORK", tc.env)
			t.Setenv("KEPLOY_POD_IP", "10.244.2.5")
			cfg := &config.Config{}
			applyHostNetworkEnv(cfg)
			if cfg.Agent.HostNetwork != tc.wantSet {
				t.Fatalf("KEPLOY_HOST_NETWORK=%q: HostNetwork = %v, want %v", tc.env, cfg.Agent.HostNetwork, tc.wantSet)
			}
			if cfg.Agent.PodIP != "10.244.2.5" {
				t.Fatalf("PodIP = %q, want 10.244.2.5", cfg.Agent.PodIP)
			}
		})
	}
}
