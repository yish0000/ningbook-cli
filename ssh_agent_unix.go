//go:build !windows

package main

import (
	"context"
	"net"
)

func dialSSHAgent(ctx context.Context) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", agentSocket())
}
