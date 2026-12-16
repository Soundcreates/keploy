package routes

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.keploy.io/server/v3/utils/bindaddr"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// findBindableNonLoopbackIPv4 returns a concrete non-loopback unicast IPv4
// address assigned to this host that can actually be bound, or nil if the test
// sandbox has no non-loopback interface.
func findBindableNonLoopbackIPv4() net.IP {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok || ipNet.IP == nil {
			continue
		}
		ip4 := ipNet.IP.To4()
		if ip4 == nil || ip4.IsUnspecified() || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsMulticast() {
			continue
		}
		sa, err := bindaddr.ParseSpecific(ip4.String())
		if err != nil {
			continue
		}
		ln, err := bindaddr.ListenTCP(context.Background(), sa, 0)
		if err == nil {
			_ = ln.Close()
			return ip4
		}
	}
	return nil
}

func reservePortForRoutesTest(t *testing.T, ip net.IP) int {
	t.Helper()
	sa, err := bindaddr.ParseSpecific(ip.String())
	if err != nil {
		t.Fatal(err)
	}
	ln, err := bindaddr.ListenTCP(context.Background(), sa, 0)
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func waitHTTP200(t *testing.T, url string) error {
	t.Helper()
	client := &http.Client{Timeout: 300 * time.Millisecond}
	deadline := time.Now().Add(3 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return lastErr
}

// TestStartAgentServerBindWiring exercises the real StartAgentServer wiring
// across docker-bridge, host-network, and native modes with an injected
// interface lister, catching regressions where isDocker, interface enumeration,
// or KEPLOY_HOST_NETWORK is silently ignored.
func TestStartAgentServerBindWiring(t *testing.T) {
	realNonLoop := findBindableNonLoopbackIPv4()
	if realNonLoop == nil {
		t.Skip("no bindable non-loopback IPv4 interface in sandbox")
	}

	origInterfaceAddrs := interfaceAddrs
	t.Cleanup(func() { interfaceAddrs = origInterfaceAddrs })
	interfaceAddrs = func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: realNonLoop, Mask: net.CIDRMask(24, 32)},
		}, nil
	}

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	t.Run("docker_bridge_binds_and_serves_non_loopback_interface", func(t *testing.T) {
		t.Setenv("KEPLOY_HOST_NETWORK", "")
		t.Setenv("KEPLOY_POD_IP", "")
		port := reservePortForRoutesTest(t, realNonLoop)
		core, logs := observer.New(zap.InfoLevel)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			StartAgentServer(ctx, zap.New(core), port, true, okHandler)
		}()
		t.Cleanup(func() { cancel(); <-done })

		if err := waitHTTP200(t, fmt.Sprintf("http://%s:%d/ping", realNonLoop.String(), port)); err != nil {
			t.Fatalf("StartAgentServer(isDocker=true) not reachable on non-loopback %s:%d: %v (logs: %v)",
				realNonLoop, port, err, logs.All())
		}
		if err := waitHTTP200(t, fmt.Sprintf("http://127.0.0.1:%d/ping", port)); err != nil {
			t.Fatalf("StartAgentServer(isDocker=true) not reachable on 127.0.0.1:%d: %v", port, err)
		}
	})

	t.Run("docker_host_network_refuses_non_loopback_interface", func(t *testing.T) {
		t.Setenv("KEPLOY_HOST_NETWORK", "1")
		t.Setenv("KEPLOY_POD_IP", "")
		port := reservePortForRoutesTest(t, net.IPv4(127, 0, 0, 1))
		core, logs := observer.New(zap.InfoLevel)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			StartAgentServer(ctx, zap.New(core), port, true, okHandler)
		}()
		t.Cleanup(func() { cancel(); <-done })

		if err := waitHTTP200(t, fmt.Sprintf("http://127.0.0.1:%d/ping", port)); err != nil {
			t.Fatalf("StartAgentServer(isDocker=true, KEPLOY_HOST_NETWORK=1) not reachable on 127.0.0.1:%d: %v", port, err)
		}
		conn, err := net.DialTimeout("tcp4", net.JoinHostPort(realNonLoop.String(), fmt.Sprintf("%d", port)), 300*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			t.Fatalf("StartAgentServer(isDocker=true, KEPLOY_HOST_NETWORK=1) unexpectedly accepted on non-loopback %s:%d (logs: %v)",
				realNonLoop, port, logs.All())
		}
		for _, entry := range logs.FilterMessage("Starting Agent's HTTP server").All() {
			if addr, ok := entry.ContextMap()["address"].(string); ok && strings.Contains(addr, realNonLoop.String()) {
				t.Fatalf("hostNetwork StartAgentServer logged non-loopback bind %q", addr)
			}
		}
	})

	t.Run("native_mode_binds_loopback_only", func(t *testing.T) {
		t.Setenv("KEPLOY_HOST_NETWORK", "")
		t.Setenv("KEPLOY_POD_IP", "")
		port := reservePortForRoutesTest(t, net.IPv4(127, 0, 0, 1))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			StartAgentServer(ctx, zap.NewNop(), port, false, okHandler)
		}()
		t.Cleanup(func() { cancel(); <-done })

		if err := waitHTTP200(t, fmt.Sprintf("http://127.0.0.1:%d/ping", port)); err != nil {
			t.Fatalf("StartAgentServer(isDocker=false) not reachable on 127.0.0.1:%d: %v", port, err)
		}
		conn, err := net.DialTimeout("tcp4", net.JoinHostPort(realNonLoop.String(), fmt.Sprintf("%d", port)), 300*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			t.Fatalf("StartAgentServer(isDocker=false) unexpectedly accepted on non-loopback %s:%d", realNonLoop, port)
		}
	})
}
