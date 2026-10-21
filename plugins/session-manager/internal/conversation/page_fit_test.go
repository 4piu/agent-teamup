package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
	"github.com/4piu/agent-teamup/protocol/limits"
)

// sizedReader is a native reader whose items have a full size and honour the preview bound the service asks for, as the
// real readers do. Turns are newest first; the cursor is the index of the next turn, issued by the reader itself.
type sizedReader struct {
	keys      []string // newest first
	itemBytes map[string][]int
	reads     []int // the limit of each read
}

func (r *sizedReader) Page(_ context.Context, _ history.Target, cursor string, limit, preview int) (history.Page, error) {
	r.reads = append(r.reads, limit)
	start := 0
	if cursor != "" {
		if _, err := fmt.Sscanf(cursor, "i%d", &start); err != nil {
			return history.Page{}, history.ErrBadCursor
		}
	}
	end := start + limit
	page := history.Page{}
	if end < len(r.keys) {
		page.NextCursor = fmt.Sprintf("i%d", end)
	} else {
		end = len(r.keys)
	}
	for _, key := range r.keys[start:end] {
		turn := history.Turn{Key: key, NativeTurnID: key, StartedAt: at(1), Inputs: []history.Input{}}
		for index, size := range r.itemBytes[key] {
			excerpt := history.NewExcerpt(strings.Repeat("x", size), preview)
			turn.Items = append(turn.Items, history.Item{ID: fmt.Sprintf("%s-i%04d", key, index), Kind: history.KindTool, Text: &excerpt})
		}
		page.Turns = append(page.Turns, turn)
	}
	return page, nil
}
func (r *sizedReader) Item(context.Context, history.Target, string, string, int64) (history.Item, error) {
	return history.Item{}, nil
}
func (r *sizedReader) Find(context.Context, history.Target, string, time.Time) (history.Finding, error) {
	return history.Finding{}, nil
}

func sizedService(reader *sizedReader) Service {
	st := &fakeStore{binding: store.Binding{ID: "bnd_x", AdapterID: "claude-stream-json", NativeLocator: "sess"}, states: map[string]string{}}
	return Service{Store: st, Readers: map[string]history.Reader{"claude-stream-json": reader}}
}

func uniformHistory(turns, itemsPerTurn, itemBytes int) *sizedReader {
	reader := &sizedReader{itemBytes: map[string][]int{}}
	for number := turns; number >= 1; number-- {
		key := fmt.Sprintf("n%03d", number)
		reader.keys = append(reader.keys, key)
		sizes := make([]int, itemsPerTurn)
		for index := range sizes {
			sizes[index] = itemBytes
		}
		reader.itemBytes[key] = sizes
	}
	return reader
}

// C-1 and C-2: every page, as sent, fits the core's limit, and walking the pages shows every turn exactly once, in order,
// by the reader's own cursor.
func TestEveryPageFitsTheResultLimitAndEveryTurnAppearsOnce(t *testing.T) {
	reader := uniformHistory(60, 6, 8<<10) // ~48 KiB a turn: 20 turns is ~1 MB, well over 256 KiB
	service := sizedService(reader)
	var seen []string
	cursor, pages := "", 0
	for {
		page, err := service.Conversation(context.Background(), "bnd_x", 20, cursor)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(page)
		if len(data) > limits.MaxServiceCommandJSONBytes {
			t.Fatalf("page %d is %d bytes, over the %d limit", pages, len(data), limits.MaxServiceCommandJSONBytes)
		}
		for _, entry := range page.Entries {
			seen = append(seen, entry.Native.Key)
			if entry.Native.OmittedItems != 0 {
				t.Fatalf("turn %s omitted items although it fits", entry.Native.Key)
			}
		}
		pages++
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
		if pages > 80 {
			t.Fatal("cursor never ends")
		}
	}
	if len(seen) != 60 {
		t.Fatalf("saw %d turns, want 60: %v", len(seen), seen)
	}
	for index, key := range seen {
		if want := fmt.Sprintf("n%03d", 60-index); key != want {
			t.Fatalf("turn %d is %s, want %s (order or duplicate)", index, key, want)
		}
	}
	if pages < 4 {
		t.Fatalf("only %d pages: the limit was not re-read smaller", pages)
	}
}

// A turn too big at 16 KiB previews but fine at smaller ones keeps every item, with shorter previews.
func TestAnOversizedTurnShortensItsPreviewsBeforeOmittingAnything(t *testing.T) {
	reader := uniformHistory(1, 40, 16<<10) // 640 KiB at full previews, 160 KiB at 4 KiB
	page, err := sizedService(reader).Conversation(context.Background(), "bnd_x", 20, "")
	if err != nil {
		t.Fatal(err)
	}
	native := page.Entries[0].Native
	data, _ := json.Marshal(page)
	if len(data) > limits.MaxServiceCommandJSONBytes || len(native.Items) != 40 || native.OmittedItems != 0 {
		t.Fatalf("bytes=%d items=%d omitted=%d", len(data), len(native.Items), native.OmittedItems)
	}
	if !native.Items[0].Text.Truncated || native.Items[0].Text.Bytes != 16<<10 {
		t.Fatalf("previews were not shortened: %+v", native.Items[0].Text)
	}
}

// C-3: a turn too big even at 1 KiB previews shows its newest items that fit, and says how many earlier ones are not shown.
func TestAHugeTurnShowsItsNewestItemsAndCountsTheOmittedOnes(t *testing.T) {
	reader := uniformHistory(2, 1, 0)
	huge := make([]int, 900)
	for index := range huge {
		huge[index] = 4 << 10 // 900 items: ~900 KiB even at 1 KiB previews
	}
	reader.itemBytes["n002"] = huge
	page, err := sizedService(reader).Conversation(context.Background(), "bnd_x", 20, "")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(page)
	if len(data) > limits.MaxServiceCommandJSONBytes {
		t.Fatalf("page is %d bytes", len(data))
	}
	big := page.Entries[0].Native
	if big.Key != "n002" || big.OmittedItems < 1 || big.OmittedItems+len(big.Items) != 900 || len(big.Items) == 0 {
		t.Fatalf("huge turn: key=%s omitted=%d shown=%d", big.Key, big.OmittedItems, len(big.Items))
	}
	// The newest items are the ones shown: the last item is the turn's last, and the shown run is contiguous.
	if last := big.Items[len(big.Items)-1].ID; last != "n002-i0899" {
		t.Fatalf("the newest item is %s", last)
	}
	if first := big.Items[0].ID; first != fmt.Sprintf("n002-i%04d", big.OmittedItems) {
		t.Fatalf("shown items do not follow the omitted ones: first %s, omitted %d", first, big.OmittedItems)
	}
	if !strings.Contains(string(data), `"omitted_items"`) {
		t.Fatal("omitted_items is not in the encoded page")
	}
	// A page whose turns fit has no omitted_items at all.
	small, err := sizedService(uniformHistory(2, 3, 100)).Conversation(context.Background(), "bnd_x", 20, "")
	if err != nil {
		t.Fatal(err)
	}
	if encoded, _ := json.Marshal(small); strings.Contains(string(encoded), "omitted_items") {
		t.Fatal("a page that fits carries omitted_items")
	}
}

// A page made only of turn records still fits: their free text is cut at a character boundary and marked.
func TestALogOnlyPageWithHugeErrorTextFitsTheResultLimit(t *testing.T) {
	huge := strings.Repeat("é", limits.MaxServiceCommandJSONBytes/2+10) // 2 bytes each, over the limit
	page := ConversationPage{Entries: []Entry{{Source: "log_only", Turns: []LogTurn{{TurnID: "trn_a", State: "rejected", Error: huge}, {TurnID: "trn_b", State: "ended", Error: "short"}}}}}
	if fitsResultLimit(page) {
		t.Fatal("the fixture already fits")
	}
	fitted := fitByOmittingItems(page)
	if !fitsResultLimit(fitted) {
		t.Fatalf("page is %d bytes, over the limit", encodedSize(fitted))
	}
	turns := fitted.Entries[0].Turns
	if !strings.HasSuffix(turns[0].Error, "…") || !utf8.ValidString(turns[0].Error) || turns[1].Error != "short" {
		t.Fatalf("errors = %d bytes valid=%t, %q", len(turns[0].Error), utf8.ValidString(turns[0].Error), turns[1].Error)
	}
	if page.Entries[0].Turns[0].Error != huge {
		t.Fatal("the input page was modified")
	}
}

// The reviewer's case: one log-only turn whose 263,168-byte error alone is over the limit, with other long text beside it.
func TestAOneRecordLogOnlyPageWithSeveralLongFieldsFits(t *testing.T) {
	long := strings.Repeat("e", 263168)
	page := ConversationPage{Entries: []Entry{{Source: "log_only", Turns: []LogTurn{{TurnID: "trn_a", State: "rejected", Error: long, RejectReason: long,
		ControlEvents: []turnlog.ControlEvent{{Kind: "cancel", Result: long}}}}}}}
	if encodedSize(page) <= limits.MaxServiceCommandJSONBytes {
		t.Fatal("the fixture already fits")
	}
	fitted := fitByOmittingItems(page)
	if encodedSize(fitted) > limits.MaxServiceCommandJSONBytes || len(fitted.Entries) != 1 || len(fitted.Entries[0].Turns) != 1 {
		t.Fatalf("size %d entries %d", encodedSize(fitted), len(fitted.Entries))
	}
	if turn := fitted.Entries[0].Turns[0]; !strings.HasSuffix(turn.Error, "…") || !strings.HasSuffix(turn.ControlEvents[0].Result, "…") {
		t.Fatalf("fields were not marked: %d %d", len(turn.Error), len(turn.ControlEvents[0].Result))
	}
}
