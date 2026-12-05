package web

import (
	"testing"
	"time"
)

func TestLimiterForgetsClientsWithTheirFullAllowance(t *testing.T) {
	t0 := time.Now()
	l := &limiter{interval: 30 * time.Second, period: time.Minute, full: make(map[string]time.Time), lastSweep: t0}
	l.wait("a", t0)                     // allowance complete again at t0+30s
	l.wait("b", t0.Add(45*time.Second)) // complete again at t0+75s
	l.wait("c", t0.Add(61*time.Second)) // a period has passed, so this sweeps
	if _, ok := l.full["a"]; ok || len(l.full) != 2 {
		t.Fatalf("clients kept = %v, want only b and c", l.full)
	}
}
