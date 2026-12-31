package server

import (
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stoppableService interface {
	Start() error
	Stop() error
	start() error
}

func forEachTransferService(t *testing.T, fn func(t *testing.T, addr string, s stoppableService)) {
	services := map[string]func(addr string) stoppableService{
		"FileTransfer":  func(addr string) stoppableService { return NewFileTransfer(addr, nil, nil, 10) },
		"StreamService": func(addr string) stoppableService { return NewStreamService(addr, nil, nil, 10) },
	}
	for name, newService := range services {
		t.Run(name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			addr := ln.Addr().String()
			require.NoError(t, ln.Close())

			fn(t, addr, newService(addr))
		})
	}
}

func assertAddrReleased(t *testing.T, addr string) {
	t.Helper()
	// a connection that is still closing can hold the port for a moment
	assert.Eventually(t, func() bool {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return false
		}
		ln.Close()
		return true
	}, 5*time.Second, 5*time.Millisecond, "the port must be released")
}

func TestTransferServiceStop(t *testing.T) {
	forEachTransferService(t, func(t *testing.T, addr string, s stoppableService) {
		require.NoError(t, s.Start())
		require.Eventually(t, func() bool {
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				return false
			}
			conn.Close()
			return true
		}, 5*time.Second, 5*time.Millisecond)

		require.NotPanics(t, func() { assert.NoError(t, s.Stop()) })
		assertAddrReleased(t, addr)

		require.NotPanics(t, func() { assert.NoError(t, s.Stop()) }, "the second Stop must be a no-op")
	})
}

func TestTransferServiceStopBeforeListening(t *testing.T) {
	forEachTransferService(t, func(t *testing.T, addr string, s stoppableService) {
		require.NotPanics(t, func() { assert.NoError(t, s.Stop()) })

		stopped := make(chan error, 1)
		go func() { stopped <- s.start() }()
		select {
		case err := <-stopped:
			assert.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("the service keeps accepting connections after Stop")
		}
		assertAddrReleased(t, addr)
	})
}
