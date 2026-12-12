//go:build acceptance

package pluginsettings

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// schemaKeys returns a plugin schema's top-level property names in file order,
// and each property as a generic object. The schema under test is the one the
// checkout ships.
func schemaKeys(t *testing.T, plugin string) ([]string, map[string]map[string]any) {
	t.Helper()
	path := filepath.Join(moduleRoot, "plugins", plugin, "schemas", "plugin.schema.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s ships no settings schema: %v", plugin, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var order []string
	// Walk to the top-level "properties" object and read its keys in order.
	depth, inProps := 0, false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch v := tok.(type) {
		case json.Delim:
			if v == '{' || v == '[' {
				depth++
			} else {
				depth--
				if inProps && depth == 1 {
					inProps = false
				}
			}
		case string:
			if depth == 1 && v == "properties" && !inProps {
				inProps = true
				continue
			}
			if inProps && depth == 2 {
				// A property name: the next token starts its object.
				order = append(order, v)
			}
		}
	}
	var doc struct {
		Properties map[string]map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	// Key tokens at depth 2 also include scalar values of the object's own
	// children only at depth 3, so order holds exactly the property names.
	var keys []string
	for _, k := range order {
		if _, ok := doc.Properties[k]; ok {
			keys = append(keys, k)
		}
	}
	return keys, doc.Properties
}

// problemLine finds a line "<file>: <key>: <reason>" (with any command prefix
// before the file name) in output.
func problemLine(out, file, key string) string {
	for _, line := range strings.Split(out, "\n") {
		i := strings.Index(line, file+": ")
		if i < 0 || (i > 0 && !strings.HasSuffix(line[:i], ": ") && strings.TrimSpace(line[:i]) != "") {
			continue
		}
		rest := strings.TrimSpace(line[i+len(file)+2:])
		if key == "" {
			if rest != "" {
				return line
			}
		} else if strings.HasPrefix(rest, key+": ") && strings.TrimSpace(rest[len(key)+2:]) != "" {
			return line
		}
	}
	return ""
}

// portOf reads the saved port from a settings object.
func portOf(t *testing.T, doc map[string]any) int {
	t.Helper()
	f, ok := doc["port"].(float64)
	if !ok {
		t.Fatalf("settings have no integer port: %v", doc)
	}
	return int(f)
}

func hostPort(t *testing.T, address string) (host string, port int) {
	t.Helper()
	h, p, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatalf("not host:port: %q", address)
	}
	n, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	return h, n
}

var addressLine = regexp.MustCompile(`(?m)^Address: (http://\S+)$`)

// startedAddress reads the address line `teamup web start` prints.
func startedAddress(t *testing.T, out string) string {
	t.Helper()
	m := addressLine.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("web start printed no Address line:\n%s", out)
	}
	return m[1]
}

// otherAddress returns a non-loopback IPv4 address of this machine, the
// eligible route for "answers from another address of the machine".
func otherAddress(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			return n.IP.String()
		}
	}
	t.Fatal("fixture precondition: this machine has no non-loopback IPv4 address")
	return ""
}

func httpGet(t *testing.T, url string) (int, string) {
	t.Helper()
	c := &http.Client{Timeout: 10 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(body)
}
