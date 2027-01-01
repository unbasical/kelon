package envoy

import (
	"context"
	"net"
	"testing"
	"time"

	pb "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	"github.com/unbasical/kelon/pkg/opa"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

type held struct {
	opa.PolicyCompiler
	entered chan struct{}
}

func (h *held) Execute(ctx context.Context, _ map[string]any) (*opa.Decision, error) {
	close(h.entered)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(100 * time.Millisecond):
		return &opa.Decision{Allow: true}, nil
	}
}

func TestGracefulStopCompletesCheck(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	h := &held{entered: make(chan struct{})}
	var compiler opa.PolicyCompiler = h
	p := &envoyExtAuthzGrpcServer{server: grpc.NewServer(), compiler: &compiler}
	l := bufconn.Listen(1 << 20)
	defer func() { _ = l.Close() }()
	pb.RegisterAuthorizationServer(p.server, p)
	go func() { _ = p.server.Serve(l) }()
	conn, err := grpc.NewClient("passthrough:///test", grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return l.Dial() }), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	c := pb.NewAuthorizationClient(conn)
	done := make(chan error, 1)
	go func() {
		_, e := c.Check(ctx, &pb.CheckRequest{Attributes: &pb.AttributeContext{Request: &pb.AttributeContext_Request{Http: &pb.AttributeContext_HttpRequest{Method: "GET", Path: "/example"}}}})
		done <- e
	}()
	select {
	case <-h.entered:
	case <-ctx.Done():
		t.Fatal("not entered")
	}
	now := time.Now()
	err = (&envoyProxy{envoy: p}).Stop(10 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	e := <-done
	t.Log("in-flight Check after Stop(10s)", status.Code(e), time.Since(now))
	if status.Code(e) != codes.OK {
		t.Fatal(e)
	}
}
