package managedlink

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWelcomedLinkLossNotifiesExactlyOnce(t *testing.T) {
	for _, cause := range []string{"eof", "unjoined-eof", "protocol", "oversize", "server-close", "write"} {
		t.Run(cause, func(t *testing.T) {
			lost := make(chan string, 4)
			joined := make(chan struct{}, 1)
			s, err := Listen(context.Background(), testLinkPath(t, filepath.Join(linkLossDir(t), "l.sock")), func(_ context.Context, f Frame) Frame {
				if f.Type == "hello" {
					return Frame{Type: "welcome", Protocol: 1}
				}
				if f.Type == "joined" {
					joined <- struct{}{}
				}
				return Frame{}
			}, func(_ context.Context, member, nonce string) { lost <- member + ":" + nonce })
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			c, err := dialTestLink(t, s.Path())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(time.Second))
			nonce := strings.Repeat("b", 64)
			enc := json.NewEncoder(c)
			if err = enc.Encode(Frame{Type: "hello", Protocol: 1, MemberID: "member", LaunchNonce: nonce}); err != nil {
				t.Fatal(err)
			}
			if _, err = bufio.NewReader(c).ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			if cause != "unjoined-eof" {
				if err = enc.Encode(Frame{Type: "joined"}); err != nil {
					t.Fatal(err)
				}
				select {
				case <-joined:
				case <-time.After(time.Second):
					t.Fatal("fixture join not handled")
				}
			}
			switch cause {
			case "eof", "unjoined-eof":
				c.Close()
			case "protocol":
				enc.Encode(Frame{Type: "invalid"})
			case "oversize":
				c.Write([]byte(strings.Repeat("x", maximumFrame+1) + "\n"))
			case "server-close":
				s.Close()
			case "write":
				s.mu.Lock()
				session := s.members["member"]
				s.mu.Unlock()
				if session == nil {
					t.Fatal("welcomed link not registered")
				}
				failTestLinkWrite(t, session)
				if session.write(Frame{Type: "land_dropped"}) {
					t.Fatal("server write unexpectedly succeeded")
				}
			}
			select {
			case got := <-lost:
				if got != "member:"+nonce {
					t.Fatal(got)
				}
			case <-time.After(time.Second):
				t.Fatal("welcomed link disappeared without actor notification")
			}
			s.Close()
			select {
			case extra := <-lost:
				t.Fatal("duplicate loss", extra)
			default:
			}
		})
	}
}
func TestRefusedLinkDoesNotNotifyLoss(t *testing.T) {
	lost := make(chan string, 1)
	s, err := Listen(context.Background(), testLinkPath(t, filepath.Join(linkLossDir(t), "l.sock")), func(context.Context, Frame) Frame { return Frame{Type: "refused", Reason: "stale_launch"} }, func(_ context.Context, member, nonce string) { lost <- member })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c, err := dialTestLink(t, s.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	json.NewEncoder(c).Encode(Frame{Type: "hello", Protocol: 1, MemberID: "member", LaunchNonce: strings.Repeat("b", 64)})
	bufio.NewReader(c).ReadString('\n')
	s.Close()
	select {
	case <-lost:
		t.Fatal("refused link produced loss")
	default:
	}
}

func linkLossDir(t *testing.T) string {
	t.Helper()
	p, err := os.MkdirTemp("", "ll-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(p) })
	return p
}
