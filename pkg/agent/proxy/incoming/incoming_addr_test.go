package proxy

import (
	"context"
	"net"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"go.keploy.io/server/v3/config"
	"go.keploy.io/server/v3/internal/testnet"
	"go.keploy.io/server/v3/pkg/agent"
	"go.keploy.io/server/v3/pkg/models"
	"go.keploy.io/server/v3/utils/bindaddr"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func reserveFreePort(t *testing.T, addr bindaddr.SpecificAddr) uint16 {
	t.Helper()
	ln, err := bindaddr.ListenTCP(context.Background(), addr, 0)
	if err != nil {
		t.Fatalf("reserveFreePort(%s): %v", addr, err)
	}
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	_ = ln.Close()
	return port
}

func TestStartIngressOnAddrsBindsExactAddrOnly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pm := New(zap.NewNop(), nil, &config.Config{})
	hook := newGoTCPIngressHook(pm)

	t.Run("loopback v4 binds 127.0.0.1 only never wildcard", func(t *testing.T) {
		origPort := reserveFreePort(t, bindaddr.Loopback4())
		newPort := reserveFreePort(t, bindaddr.Loopback4())
		appAddr := bindaddr.AppAddr{Kind: bindaddr.AppBindV4, Addr: netip.AddrFrom4([4]byte{127, 0, 0, 1})}
		if err := hook.StartIngressOnAddrs(ctx, origPort, newPort, []bindaddr.AppAddr{appAddr}); err != nil {
			t.Fatalf("StartIngressOnAddrs: %v", err)
		}
		defer func() { _ = hook.StopIngress(origPort) }()

		hook.mu.Lock()
		st := hook.forwarders[origPort]
		hook.mu.Unlock()
		if st == nil {
			t.Fatalf("no forwarder state recorded for port %d", origPort)
		}
		st.mu.Lock()
		if len(st.listeners) != 1 {
			st.mu.Unlock()
			t.Fatalf("listener count = %d, want 1 (127.0.0.1 only)", len(st.listeners))
		}
		ln := st.listeners[appAddr]
		st.mu.Unlock()
		if ln == nil {
			t.Fatalf("missing listener for %s", appAddr)
		}
		ta := ln.Addr().(*net.TCPAddr)
		if !ta.IP.Equal(net.IPv4(127, 0, 0, 1)) {
			t.Fatalf("listener IP = %s, want 127.0.0.1 (must never widen to 0.0.0.0)", ta.IP)
		}

		// Duplicate address event is a clean no-op.
		if err := hook.StartIngressOnAddrs(ctx, origPort, newPort, []bindaddr.AppAddr{appAddr}); err != nil {
			t.Fatalf("duplicate StartIngressOnAddrs: %v", err)
		}
		st.mu.Lock()
		cnt := len(st.listeners)
		st.mu.Unlock()
		if cnt != 1 {
			t.Fatalf("listener count after dup = %d, want 1", cnt)
		}
	})

	t.Run("nginx pattern 0.0.0.0 then [::] V6ONLY=1 adds second listener on same port", func(t *testing.T) {
		probe6, err := bindaddr.ListenTCP(ctx, bindaddr.Loopback6(), 0)
		if err != nil {
			t.Skipf("IPv6 unavailable in test environment: %v", err)
		}
		_ = probe6.Close()

		origPort := reserveFreePort(t, bindaddr.Loopback4())
		newPort := reserveFreePort(t, bindaddr.Loopback4())
		v4Any := bindaddr.AppAddr{Kind: bindaddr.AppBindV4, Addr: netip.IPv4Unspecified()}
		v6Any := bindaddr.AppAddr{Kind: bindaddr.AppBindV6, Addr: netip.IPv6Unspecified()}

		if err := hook.StartIngressOnAddrs(ctx, origPort, newPort, []bindaddr.AppAddr{v4Any}); err != nil {
			t.Fatalf("first StartIngressOnAddrs(0.0.0.0): %v", err)
		}
		defer func() { _ = hook.StopIngress(origPort) }()

		if err := hook.StartIngressOnAddrs(ctx, origPort, newPort, []bindaddr.AppAddr{v6Any}); err != nil {
			t.Fatalf("second StartIngressOnAddrs([::] V6ONLY): %v", err)
		}
		hook.mu.Lock()
		st := hook.forwarders[origPort]
		hook.mu.Unlock()
		st.mu.Lock()
		gotCount := len(st.listeners)
		st.mu.Unlock()
		if gotCount != 2 {
			t.Fatalf("nginx listener count = %d, want 2 (0.0.0.0 + [::] V6ONLY)", gotCount)
		}
	})

	t.Run("ListenForIngressEvents fails closed on unknown non-zero bind kind", func(t *testing.T) {
		core, logs := observer.New(zap.ErrorLevel)
		events := make(chan models.IngressEvent, 1)
		hooks := holdingHooks{fakePortHolder: &fakePortHolder{}, events: events}
		pmErr := New(zap.New(core), hooks, &config.Config{})
		events <- models.IngressEvent{PID: 123, Family: 10, OrigAppPort: 18080, NewAppPort: 28080, BindKind: 7}
		close(events)

		pmErr.ListenForIngressEvents(ctx)

		if logs.FilterMessageSnippet("missing valid bind address").Len() != 1 {
			t.Fatalf("expected 1 fail-closed error log, got %d: %v", logs.Len(), logs.All())
		}
		pmErr.mu.Lock()
		activeCount := len(pmErr.active)
		pmErr.mu.Unlock()
		if activeCount != 0 {
			t.Fatalf("active forwarders = %d, want 0 (fail closed)", activeCount)
		}
	})

	t.Run("AppBindV6Dual downgraded beside AppBindV4 still targets IPv4 loopback", func(t *testing.T) {
		v4Any := bindaddr.AppAddr{Kind: bindaddr.AppBindV4, Addr: netip.IPv4Unspecified()}
		v6Dual := bindaddr.AppAddr{Kind: bindaddr.AppBindV6Dual, Addr: netip.IPv6Unspecified()}
		v6Only := bindaddr.AppAddr{Kind: bindaddr.AppBindV6, Addr: netip.IPv6Unspecified()}
		if got := forwardTargetAddr(v4Any, 9001); got != "127.0.0.1:9001" {
			t.Fatalf("forwardTargetAddr(v4Any) = %q, want 127.0.0.1:9001", got)
		}
		if got := forwardTargetAddr(v6Dual, 9001); got != "127.0.0.1:9001" {
			t.Fatalf("forwardTargetAddr(v6Dual) = %q, want 127.0.0.1:9001", got)
		}
		if got := forwardTargetAddr(v6Only, 9001); got != "[::1]:9001" {
			t.Fatalf("forwardTargetAddr(v6Only) = %q, want [::1]:9001", got)
		}
	})
}

type legacyPeerBindEvents struct {
	agent.Hooks
	ch chan models.IngressEvent
}

func (h legacyPeerBindEvents) WatchBindEvents(context.Context) (<-chan models.IngressEvent, error) {
	return h.ch, nil
}

// TestRV5670PeerEventWithoutBindKindStartsAForwarder ensures that an older peer
// sending only PID/Family/OrigAppPort/NewAppPort (BindKind == 0) still starts a
// working ingress forwarder on the app's advertised port (rolling-upgrade safe).
func TestRV5670PeerEventWithoutBindKindStartsAForwarder(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	ch := make(chan models.IngressEvent, 1)
	pm := &IngressProxyManager{
		logger:      zap.New(core),
		active:      make(map[uint16]proxyStop),
		hooks:       legacyPeerBindEvents{ch: ch},
		tcChan:      make(chan *models.TestCase, 4),
		samplingSem: make(chan struct{}, 1),
	}
	pm.ingressHook = newGoTCPIngressHook(pm)

	app := oneShotUpstream(t, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
	orig := uint16(testnet.ReservedPort(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { pm.ListenForIngressEvents(ctx); close(done) }()
	t.Cleanup(func() { close(ch); <-done })
	ch <- models.IngressEvent{PID: 4242, Family: 2, OrigAppPort: orig, NewAppPort: portOf(t, app)}

	deadline := time.Now().Add(5 * time.Second)
	for {
		pm.mu.Lock()
		_, active := pm.active[orig]
		pm.mu.Unlock()
		if active {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no forwarder for the app's port %d after the peer's bind event; ERRORs: %v",
				orig, logs.FilterLevelExact(zapcore.ErrorLevel).All())
		}
		time.Sleep(10 * time.Millisecond)
	}
	var c net.Conn
	var err error
	for time.Now().Before(deadline) {
		if c, err = net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(orig))), time.Second); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("the app's advertised port %d takes no call: %v", orig, err)
	}
	_ = c.Close()
}
