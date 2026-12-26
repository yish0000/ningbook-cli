package main

import (
	"context"
	"net"

	"github.com/Microsoft/go-winio"
)

func dialSSHAgent(ctx context.Context) (net.Conn, error) {
	address := agentSocket()
	if address == "" {
		address = `\\.\pipe\openssh-ssh-agent`
	}
	return winio.DialPipeContext(ctx, address)
}
