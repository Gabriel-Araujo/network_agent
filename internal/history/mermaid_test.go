package history

import "testing"

func TestProjectMermaidRepair(t *testing.T) {
	original := Message{ID: "answer", Role: RoleAgent, Status: StatusDone, Content: "original"}
	started := Message{Role: RoleRepair, MermaidRepair: &MermaidRepair{AttemptID: "attempt", MessageID: "answer", State: MermaidRepairStarted}}
	candidate := Message{Role: RoleRepair, MermaidRepair: &MermaidRepair{AttemptID: "attempt", MessageID: "answer", State: MermaidRepairCandidate}}
	accepted := Message{Role: RoleRepair, MermaidRepair: &MermaidRepair{AttemptID: "attempt", MessageID: "answer", State: MermaidRepairAccepted, CorrectedContent: "corrected"}}
	conv := Conversation{Messages: []Message{{ID: "question", Role: RoleUser}, original, started, candidate, accepted}}

	view := ProjectConversation(conv)
	if len(view.Messages) != 2 || view.Messages[1].Content != "original" || view.Messages[1].MermaidRepair == nil || view.Messages[1].MermaidRepair.CorrectedContent != "corrected" {
		t.Fatalf("view = %+v", view.Messages)
	}
	transcript := ProjectTranscript(conv.Messages)
	if len(transcript) != 2 || transcript[1].Content != "corrected" {
		t.Fatalf("transcript = %+v", transcript)
	}
	if conv.Messages[1].Content != "original" || len(conv.Messages) != 5 {
		t.Fatal("projection changed the stored conversation")
	}
}

func TestProjectMermaidRepairInterruptedOrRejected(t *testing.T) {
	for _, state := range []MermaidRepairState{MermaidRepairStarted, MermaidRepairCandidate, MermaidRepairRejected, MermaidRepairFailed} {
		t.Run(string(state), func(t *testing.T) {
			messages := []Message{
				{ID: "answer", Role: RoleAgent, Status: StatusDone, Content: "original"},
				{Role: RoleRepair, MermaidRepair: &MermaidRepair{AttemptID: "attempt", MessageID: "answer", State: state, CorrectedContent: "candidate"}},
			}
			view := ProjectConversation(Conversation{Messages: messages})
			if len(view.Messages) != 1 || view.Messages[0].MermaidRepair == nil {
				t.Fatalf("view = %+v", view.Messages)
			}
			if got := ProjectTranscript(messages); len(got) != 1 || got[0].Content != "original" {
				t.Fatalf("transcript = %+v", got)
			}
		})
	}
}

func TestProjectMermaidRepairIgnoresUnrelatedAttempt(t *testing.T) {
	messages := []Message{
		{ID: "answer", Role: RoleAgent, Content: "original"},
		{Role: RoleRepair, MermaidRepair: &MermaidRepair{AttemptID: "one", MessageID: "answer", State: MermaidRepairStarted}},
		{Role: RoleRepair, MermaidRepair: &MermaidRepair{AttemptID: "two", MessageID: "answer", State: MermaidRepairAccepted, CorrectedContent: "unrelated"}},
	}
	if got := ProjectTranscript(messages); len(got) != 1 || got[0].Content != "original" {
		t.Fatalf("transcript = %+v", got)
	}
}

func TestProjectThinkingPreservedInConversationAndStrippedFromTranscript(t *testing.T) {
	sessions := []ThinkingSession{
		{ID: "t1", Content: "pensamento 1"},
		{ID: "t2", Label: "01-intent", Content: "pensamento 2"},
	}
	conv := Conversation{Messages: []Message{
		{ID: "u1", Role: RoleUser, Status: StatusDone, Content: "oi"},
		{ID: "a1", Role: RoleAgent, Status: StatusDone, Content: "olá", Thinking: sessions},
	}}

	view := ProjectConversation(conv)
	if len(view.Messages[1].Thinking) != 2 || view.Messages[1].Thinking[0].Content != "pensamento 1" || view.Messages[1].Thinking[1].Label != "01-intent" {
		t.Fatalf("ProjectConversation perdeu Thinking: %+v", view.Messages[1].Thinking)
	}

	transcript := ProjectTranscript(conv.Messages)
	if len(transcript) != 2 || len(transcript[1].Thinking) != 0 {
		t.Fatalf("ProjectTranscript deveria zerar Thinking, recebeu %+v", transcript[1].Thinking)
	}
	if len(conv.Messages[1].Thinking) != 2 {
		t.Fatal("ProjectTranscript mutou a conversa original")
	}
}
