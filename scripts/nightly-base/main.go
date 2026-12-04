// Command nightly-base prints the base version of the next nightly release
// (AT-505 RC-2) from the repository's tags, one per line on standard input.
// It is release tooling, not a shipped Teamup command.
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"github.com/4piu/agent-teamup/internal/packageacquire"
)

func main() {
	var tags []string
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		if tag := strings.TrimSpace(scanner.Text()); tag != "" {
			tags = append(tags, tag)
		}
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "nightly-base: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(packageacquire.NightlyBase(tags))
}
