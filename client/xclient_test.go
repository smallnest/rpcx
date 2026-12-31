package client

import (
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"fmt"

	testutils "github.com/smallnest/rpcx/_testutils"
	"github.com/smallnest/rpcx/protocol"
	"github.com/smallnest/rpcx/server"
	"github.com/smallnest/rpcx/share"
)

func TestXClient_Thrift(t *testing.T) {
	s := server.NewServer()
	s.RegisterName("Arith", new(Arith), "")
	go s.Serve("tcp", "127.0.0.1:0")
	defer s.Close()
	time.Sleep(500 * time.Millisecond)

	addr := s.Address().String()

	opt := Option{
		Retries:        1,
		RPCPath:        share.DefaultRPCPath,
		ConnectTimeout: 10 * time.Second,
		SerializeType:  protocol.Thrift,
		CompressType:   protocol.None,
		BackupLatency:  10 * time.Millisecond,
	}

	d, err := NewPeer2PeerDiscovery("tcp@"+addr, "desc=a test service")
	if err != nil {
		t.Fatalf("failed to NewPeer2PeerDiscovery: %v", err)
	}

	xclient := NewXClient("Arith", Failtry, RandomSelect, d, opt)

	defer xclient.Close()

	args := testutils.ThriftArgs_{}
	args.A = 200
	args.B = 100

	reply := testutils.ThriftReply{}

	err = xclient.Call(context.Background(), "ThriftMul", &args, &reply)
	if err != nil {
		t.Fatalf("failed to call: %v", err)
	}

	fmt.Println(reply.C)
	if reply.C != 20000 {
		t.Fatalf("expect 20000 but got %d", reply.C)
	}
}

func TestXClient_IT(t *testing.T) {
	s := server.NewServer()
	s.RegisterName("Arith", new(Arith), "")
	go s.Serve("tcp", "127.0.0.1:0")
	defer s.Close()
	time.Sleep(500 * time.Millisecond)

	addr := s.Address().String()

	d, err := NewPeer2PeerDiscovery("tcp@"+addr, "desc=a test service")
	if err != nil {
		t.Fatalf("failed to NewPeer2PeerDiscovery: %v", err)
	}

	xclient := NewXClient("Arith", Failtry, RandomSelect, d, DefaultOption)

	defer xclient.Close()

	args := &Args{
		A: 10,
		B: 20,
	}

	reply := &Reply{}
	err = xclient.Call(context.Background(), "Mul", args, reply)
	if err != nil {
		t.Fatalf("failed to call: %v", err)
	}

	if reply.C != 200 {
		t.Fatalf("expect 200 but got %d", reply.C)
	}
}

type delayedPrimary struct {
	stubClient
	err error
}

func (p *delayedPrimary) Go(ctx context.Context, sp, sm string, args, reply any, done chan *Call) *Call {
	call := &Call{Reply: reply, Done: done, Error: p.err}
	time.AfterFunc(3*time.Second, func() {
		reply.(*Reply).C = 42
		call.done()
	})
	return call
}

func TestFailbackupWhenBackupCannotStart(t *testing.T) {
	primaryErr := errors.New("primary failed")
	for _, tt := range []struct {
		name       string
		primaryErr error
		timeout    time.Duration
		wantErr    error
		wantReply  int
	}{
		{"success", nil, 5 * time.Second, nil, 42},
		{"primary error", primaryErr, 5 * time.Second, primaryErr, 0},
		{"timeout", nil, 2 * time.Second, context.DeadlineExceeded, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				primary := &delayedPrimary{err: tt.primaryErr}
				c := &xClient{
					failMode:     Failbackup,
					option:       Option{BackupLatency: time.Second},
					cachedClient: map[string]RPCClient{"primary": primary},
					// Call and the first Go select the primary. The backup finds no server.
					selector: &roundRobinSelector{servers: []string{"primary", "primary", ""}},
				}
				ctx, cancel := context.WithTimeout(context.Background(), tt.timeout)
				defer cancel()
				var reply Reply
				err := c.Call(ctx, "Mul", &Args{A: 6, B: 7}, &reply)
				if err != tt.wantErr || reply.C != tt.wantReply {
					t.Fatalf("got (%v, %d), want (%v, %d)", err, reply.C, tt.wantErr, tt.wantReply)
				}
				if c.cachedClient["primary"] != primary {
					t.Fatal("failed backup evicted the primary")
				}
			})
		})
	}
}

func TestFailbackupWhenNeitherCallStarts(t *testing.T) {
	c := &xClient{failMode: Failbackup, selector: &roundRobinSelector{}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := c.Call(ctx, "Mul", &Args{}, &Reply{}); err != ErrXClientNoServer {
		t.Fatalf("got %v, want %v", err, ErrXClientNoServer)
	}
}

// The server accepts every connection and drops it once a request arrives, so
// redialing works but no attempt gets a reply.
func TestSendRawReturnsErrorWhenEveryAttemptFails(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, _ = conn.Read(make([]byte, 1))
				_ = conn.Close()
			}()
		}
	}()

	for _, failMode := range []FailMode{Failfast, Failtry, Failover} {
		t.Run(failMode.String(), func(t *testing.T) {
			d, err := NewPeer2PeerDiscovery("tcp@"+ln.Addr().String(), "")
			if err != nil {
				t.Fatal(err)
			}
			xclient := NewXClient("Arith", failMode, RandomSelect, d, DefaultOption)
			defer xclient.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _, err = xclient.SendRaw(ctx, protocol.NewMessage())
			if err == nil || contextCanceled(err) {
				t.Fatalf("got %v, want a connection error", err)
			}
		})
	}
}

type rawClient struct {
	stubClient
	payload []byte
	err     error
}

func (c *rawClient) SendRaw(ctx context.Context, r *protocol.Message) (map[string]string, []byte, error) {
	return nil, c.payload, c.err
}

func TestSendRawFailoverUsesNextServer(t *testing.T) {
	c := &xClient{
		failMode: Failover,
		option:   Option{Retries: 1},
		Plugins:  &pluginContainer{},
		selector: &roundRobinSelector{servers: []string{"s1", "s2"}},
		cachedClient: map[string]RPCClient{
			"s1": &rawClient{err: errors.New("connection lost")},
			"s2": &rawClient{payload: []byte("pong")},
		},
	}
	_, payload, err := c.SendRaw(context.Background(), protocol.NewMessage())
	if err != nil || string(payload) != "pong" {
		t.Fatalf("got (%q, %v), want (\"pong\", nil)", payload, err)
	}
}

func TestXClient_filterByStateAndGroup(t *testing.T) {
	servers := map[string]string{"a": "", "b": "state=inactive&ops=10", "c": "ops=20", "d": "group=test1&group=test&ops=20"}
	filterByStateAndGroup("test", servers)
	if _, ok := servers["b"]; ok {
		t.Error("has not remove inactive node")
	}
	if _, ok := servers["a"]; ok {
		t.Error("has not remove inactive node")
	}
	if _, ok := servers["c"]; ok {
		t.Error("has not remove inactive node")
	}
	if _, ok := servers["d"]; !ok {
		t.Error("node must be removed")
	}

	filterByStateAndGroup("test1", servers)

	if _, ok := servers["d"]; !ok {
		t.Error("node must be removed")
	}
}

func TestUncoverError(t *testing.T) {
	var e error = strErr("error")
	if uncoverError(e) {
		t.Fatalf("expect false but get true")
	}

	if uncoverError(context.DeadlineExceeded) {
		t.Fatalf("expect false but get true")
	}

	if uncoverError(context.Canceled) {
		t.Fatalf("expect false but get true")
	}

	e = errors.New("error")
	if !uncoverError(e) {
		t.Fatalf("expect true but get false")
	}
}
