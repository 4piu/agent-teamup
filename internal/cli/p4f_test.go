package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestP4fPriorityPrompt(t *testing.T) {
	options := chatOptions{command: "send", values: map[string][]string{"channel": {"channel"}, "to": {"member"}, "text": {"message"}}}
	var output bytes.Buffer
	client := &chatAPIClient{}
	if err := client.prepareChat(context.Background(), &options, chatSession{}, strings.NewReader("1\n"), &output, true); err != nil {
		t.Fatal(err)
	}
	if want := "Priority: [1] normal  [2] urgent (now)  [3] low (later)\nChoice [1]: "; output.String() != want {
		t.Fatalf("prompt=%q, want %q", output.String(), want)
	}
}
