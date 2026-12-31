package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smallnest/rpcx/server"
	"github.com/smallnest/rpcx/share"
)

var fileTransferTestToken = []byte("0123456789abcdef0123456789abcdef")

// fileTransferTestService hands out the address of a listener owned by the test.
type fileTransferTestService struct {
	addr string
}

func (s *fileTransferTestService) TransferFile(ctx context.Context, args *share.FileTransferArgs, reply *share.FileTransferReply) error {
	*reply = share.FileTransferReply{Token: fileTransferTestToken, Addr: s.addr}
	return nil
}

// newFileTransferTestClient returns a client whose SendFile connects to the returned listener.
func newFileTransferTestClient(t *testing.T) (XClient, net.Listener) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })

	rpcLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}
	s := server.NewServer()
	if err := s.RegisterName(share.SendFileServiceName, &fileTransferTestService{addr: ln.Addr().String()}, ""); err != nil {
		t.Fatalf("failed to register: %v", err)
	}
	go s.ServeListener("tcp", rpcLn)
	t.Cleanup(func() { s.Close() })

	d, err := NewPeer2PeerDiscovery("tcp@"+rpcLn.Addr().String(), "")
	if err != nil {
		t.Fatalf("failed to NewPeer2PeerDiscovery: %v", err)
	}
	xclient := NewXClient(share.SendFileServiceName, Failfast, RandomSelect, d, DefaultOption)
	t.Cleanup(func() { xclient.Close() })

	return xclient, ln
}

func TestSendFileReturnsContextError(t *testing.T) {
	// Larger than the socket buffers, so SendFile cannot finish before the receiver drains the connection.
	const fileSize = 64 << 20
	fileName := filepath.Join(t.TempDir(), "large.bin")
	if err := os.WriteFile(fileName, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(fileName, fileSize); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		timeout time.Duration
		cancel  bool
		want    error
	}{
		{name: "canceled", timeout: time.Minute, cancel: true, want: context.Canceled},
		{name: "deadline exceeded", timeout: time.Second, want: context.DeadlineExceeded},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			xclient, ln := newFileTransferTestClient(t)
			ctx, cancel := context.WithTimeout(context.Background(), tt.timeout)
			defer cancel()

			received := make(chan int64, 1)
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					received <- -1
					return
				}
				defer conn.Close()

				// The token and the start of the file, then nothing until ctx is done.
				n, _ := io.ReadFull(conn, make([]byte, len(fileTransferTestToken)+1))
				if tt.cancel {
					cancel()
				}
				<-ctx.Done()
				rest, _ := io.Copy(io.Discard, conn)
				received <- int64(n-len(fileTransferTestToken)) + rest
			}()

			err := xclient.SendFile(ctx, fileName, 0, nil)
			if !errors.Is(err, tt.want) {
				t.Errorf("expect %v but got %v", tt.want, err)
			}

			ln.Close()
			if n := <-received; n <= 0 || n >= fileSize {
				t.Errorf("expect a partial transfer but the server received %d of %d bytes", n, fileSize)
			}
		})
	}
}

func TestSendFileComplete(t *testing.T) {
	tests := []struct {
		name string
		size int
	}{
		{name: "empty file", size: 0},
		{name: "several chunks", size: 3*FileTransferBufferSize + 7},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := bytes.Repeat([]byte("rpcx!"), tt.size/5+1)[:tt.size]
			fileName := filepath.Join(t.TempDir(), "small.bin")
			if err := os.WriteFile(fileName, content, 0o600); err != nil {
				t.Fatal(err)
			}

			xclient, ln := newFileTransferTestClient(t)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()

			received := make(chan []byte, 1)
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					received <- nil
					return
				}
				defer conn.Close()
				data, _ := io.ReadAll(conn)
				received <- data
			}()

			if err := xclient.SendFile(ctx, fileName, 0, nil); err != nil {
				t.Fatalf("failed to send file: %v", err)
			}
			want := append(append([]byte{}, fileTransferTestToken...), content...)
			if got := <-received; !bytes.Equal(got, want) {
				t.Errorf("server received %d bytes, expect %d bytes with the same content", len(got), len(want))
			}
		})
	}
}
