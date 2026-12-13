package memories_test

import (
	"reflect"
	"sync"
	"testing"

	"github.com/TongTong313/merakcode/internal/engine/contexts/memories"
	"github.com/TongTong313/merakcode/internal/engine/messages"
)

func TestShortTermHistory(t *testing.T) {
	var history memories.ShortTerm = memories.NewInMemory()
	first := messages.NewUserText("first")
	second := messages.NewUserText("second")
	if err := history.Append(first); err != nil {
		t.Fatal(err)
	}
	if err := history.Append(second); err != nil {
		t.Fatal(err)
	}
	checkHistory(t, history, first, second)

	summary := messages.NewSummary("recap")
	if err := history.Replace([]messages.Message{
		summary,
	}); err != nil {
		t.Fatal(err)
	}
	checkHistory(t, history, summary)
	if err := history.Clear(); err != nil {
		t.Fatal(err)
	}
	if got := history.Messages(); len(got) != 0 {
		t.Fatalf("after Clear, history = %+v", got)
	}
	if err := history.Append(second, first); err != nil {
		t.Fatal(err)
	}
	checkHistory(t, history, second, first)
}

func checkHistory(t *testing.T, history memories.ShortTerm, want ...messages.Message) {
	t.Helper()
	if got := history.Messages(); !reflect.DeepEqual(got, want) {
		t.Fatalf("history = %+v, want %+v", got, want)
	}
}

func TestHistoryOwnsItsMessages(t *testing.T) {
	for _, operation := range []string{
		"Append",
		"Replace",
	} {
		t.Run(operation, func(t *testing.T) {
			var history memories.ShortTerm = memories.NewInMemory()
			input := []messages.Message{
				messages.NewUserText("original"),
			}
			want := input[0].Clone()
			var err error
			switch operation {
			case "Append":
				err = history.Append(input...)
			case "Replace":
				err = history.Replace(input)
			}
			if err != nil {
				t.Fatal(err)
			}
			input[0].Parts[0].Text = "changed by writer"
			input[0] = messages.Message{}
			checkHistory(t, history, want)
		})
	}
	t.Run("Messages", func(t *testing.T) {
		var history memories.ShortTerm = memories.NewInMemory()
		want := messages.NewUserText("original")
		if err := history.Append(want.Clone()); err != nil {
			t.Fatal(err)
		}
		snapshot := history.Messages()
		snapshot[0].Parts[0].Text = "changed by reader"
		snapshot[0] = messages.Message{}
		checkHistory(t, history, want)
	})
}

func TestConcurrentHistory(t *testing.T) {
	var history memories.ShortTerm = memories.NewInMemory()
	summary := messages.NewSummary("recap")
	first, second := messages.NewUserText("first"), messages.NewUserText("second")
	if err := history.Append(summary); err != nil {
		t.Fatal(err)
	}

	// Replace resets to the summary; every Append adds a complete pair after it.
	checkSnapshot := func() {
		snapshot := history.Messages()
		if len(snapshot)%2 != 1 || snapshot[0].ID != summary.ID {
			t.Errorf("incomplete history: %+v", snapshot)
			return
		}
		for i := 1; i < len(snapshot); i += 2 {
			if snapshot[i].ID != first.ID || snapshot[i+1].ID != second.ID {
				t.Errorf("incomplete pair at index %d: %+v", i, snapshot[i:i+2])
				return
			}
		}
	}

	start := make(chan struct{})
	var workers sync.WaitGroup
	for _, operation := range []string{
		"Append",
		"Append",
		"Replace",
		"Messages",
	} {
		workers.Go(func() {
			<-start
			for range 80 {
				var err error
				switch operation {
				case "Append":
					err = history.Append(first, second)
				case "Replace":
					err = history.Replace([]messages.Message{
						summary,
					})
				case "Messages":
					checkSnapshot()
				}
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	close(start)
	workers.Wait()
	checkSnapshot()
}
