package webui

import (
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"testing"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

var testPipeNumber atomic.Uint64

func testCoreSocketPath(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf(`\\.\pipe\teamup-webui-test-%d-%d`, os.Getpid(), testPipeNumber.Add(1))
}

func listenTestCore(address string) (net.Listener, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return winio.ListenPipe(address, &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;" + user.User.Sid.String() + ")",
	})
}
