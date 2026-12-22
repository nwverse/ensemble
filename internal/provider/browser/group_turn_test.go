package browser

import "testing"

func TestGroupGeminiTurnBinding(t *testing.T) {
	turns := geminiLongTurn(2, "second", `"new"`) + ", " + geminiLongTurn(1, "first", `"old"`)
	msgs, _ := runGeminiTurnsStatus(t, turns, nil, nil, nil)
	if len(msgs) != 4 || msgs[1].ReplyTo != "r_1:u" || msgs[3].ReplyTo != "r_2:u" {
		t.Fatal(msgs)
	}
	msgs, _ = runGeminiTurnsStatus(t, turns, nil, []string{"task_1"}, nil)
	if len(msgs) != 4 || msgs[3].ReplyTo != "" {
		t.Fatal("waiting turn reported as complete")
	}
}
