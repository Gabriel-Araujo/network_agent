package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/agent"
	"github.com/Gabriel-Araujo/network_agent/internal/history"
	"github.com/Gabriel-Araujo/network_agent/internal/turn"
)

// TestAskAgentPersistsThinkingAndNeverResendsToProvider prova ponta a ponta na
// superfície da UI (cmd/ui):
//  1. Sessões de Thinking (inclusive seguidas) são persistidas no histórico em
//     disco e retornadas em ListConversations / AskAgent.
//  2. No turno seguinte, o transcript enviado ao provedor NÃO contém nenhum
//     texto das sessões de Thinking salvas.
//  3. Turnos que falham após produzir Thinking também preservam essas sessões
//     na mensagem de erro.
func TestAskAgentPersistsThinkingAndNeverResendsToProvider(t *testing.T) {
	fp := &fakeProvider{reply: "Resposta do turno 2"}
	srv := httptest.NewServer(http.HandlerFunc(fp.handler))
	defer srv.Close()

	a, events := novoAppDeTeste(t, srv.URL, 128000)

	conv, err := a.CreateConversation("Teste Thinking")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	// Turno 1: produz duas sessões consecutivas de Thinking e emite eventos ao vivo.
	trocaOTurno(t, func(ctx context.Context, _ *agent.Agent, _ []history.Message, input string, st turn.State) (turn.Outcome, turn.State, error) {
		a.emitThinking(conv.ID, turn.ThinkingEvent{SessionID: "t1", Label: "01-intent", Delta: "SEGREDO_PENSAMENTO_1", Done: true})
		a.emitThinking(conv.ID, turn.ThinkingEvent{SessionID: "t2", Delta: "SEGREDO_PENSAMENTO_2", Done: true})
		return turn.Outcome{
			Text:   "Resposta do turno 1",
			Prompt: input,
			Thinking: []history.ThinkingSession{
				{ID: "t1", Label: "01-intent", Content: "SEGREDO_PENSAMENTO_1"},
				{ID: "t2", Content: "SEGREDO_PENSAMENTO_2"},
			},
		}, st, nil
	})

	conv1, err := a.AskAgent(conv.ID, "Pergunta 1")
	if err != nil {
		t.Fatalf("AskAgent turno 1: %v", err)
	}
	if len(conv1.Messages) != 2 {
		t.Fatalf("esperava 2 mensagens, vieram %d", len(conv1.Messages))
	}
	gotThinking := conv1.Messages[1].Thinking
	if len(gotThinking) != 2 {
		t.Fatalf("esperava 2 sessões de thinking gravadas, vieram %d: %+v", len(gotThinking), gotThinking)
	}
	if gotThinking[0].ID != "t1" || gotThinking[0].Label != "01-intent" || gotThinking[0].Content != "SEGREDO_PENSAMENTO_1" {
		t.Errorf("Thinking[0] = %+v", gotThinking[0])
	}
	if gotThinking[1].ID != "t2" || gotThinking[1].Content != "SEGREDO_PENSAMENTO_2" {
		t.Errorf("Thinking[1] = %+v", gotThinking[1])
	}

	// Eventos agent:thinking devem ter sido emitidos antes do agent:done.
	names := events.names()
	if names[0] != "agent:status" || names[len(names)-1] != "agent:done" {
		t.Errorf("ordem de eventos inesperada: %v", names)
	}
	thinkingEvents := 0
	for _, n := range names {
		if n == "agent:thinking" {
			thinkingEvents++
		}
	}
	if thinkingEvents != 2 {
		t.Errorf("esperava 2 eventos agent:thinking, vieram %d (%v)", thinkingEvents, names)
	}

	// Releitura do disco via ListConversations preserva as duas sessões intactas.
	listed, err := a.ListConversations()
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	if len(listed) != 1 || len(listed[0].Messages[1].Thinking) != 2 {
		t.Fatalf("ListConversations não preservou Thinking: %+v", listed)
	}

	// Turno 2: usa o provedor de mentira real via turnoSoDoChat e garante que o
	// transcript enviado ao provedor NÃO contém o texto das sessões de thinking.
	trocaOTurno(t, turnoSoDoChat)
	if _, err := a.AskAgent(conv.ID, "Pergunta 2"); err != nil {
		t.Fatalf("AskAgent turno 2: %v", err)
	}
	reqBytes, _ := json.Marshal(fp.request(t, 0))
	if strings.Contains(string(reqBytes), "SEGREDO_PENSAMENTO_1") || strings.Contains(string(reqBytes), "SEGREDO_PENSAMENTO_2") {
		t.Fatalf("thinking do turno 1 vazou na requisição do turno 2: %s", reqBytes)
	}

	// Turno 3: falha depois de produzir thinking parcial — a mensagem de erro no
	// disco deve preservar o thinking para o usuário inspecionar.
	trocaOTurno(t, func(ctx context.Context, _ *agent.Agent, _ []history.Message, input string, st turn.State) (turn.Outcome, turn.State, error) {
		return turn.Outcome{
			Prompt: input,
			Thinking: []history.ThinkingSession{
				{ID: "t3", Content: "Raciocínio antes da queda"},
			},
		}, st, errors.New("conexão interrompida")
	})
	conv3, err := a.AskAgent(conv.ID, "Pergunta 3")
	if err != nil {
		t.Fatalf("AskAgent turno 3 não deveria retornar erro da ponte: %v", err)
	}
	last := conv3.Messages[len(conv3.Messages)-1]
	if last.Status != history.StatusError {
		t.Fatalf("esperava status error, veio %q", last.Status)
	}
	if len(last.Thinking) != 1 || last.Thinking[0].Content != "Raciocínio antes da queda" {
		t.Fatalf("thinking parcial não foi preservado na mensagem de erro: %+v", last.Thinking)
	}
}
