package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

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

func TestThinkingCoalescer(t *testing.T) {
	var (
		mu   sync.Mutex
		got  []turn.ThinkingEvent
		done = make(chan struct{}, 1)
	)
	emit := func(ev turn.ThinkingEvent) {
		mu.Lock()
		got = append(got, ev)
		mu.Unlock()
		select {
		case done <- struct{}{}:
		default:
		}
	}
	snapshot := func() []turn.ThinkingEvent {
		mu.Lock()
		defer mu.Unlock()
		cp := make([]turn.ThinkingEvent, len(got))
		copy(cp, got)
		return cp
	}

	c := newThinkingCoalescer(40*time.Millisecond, emit)

	// 1. Primeiro delta da sessão s1 emite imediatamente (UI mostra "Pensando…" na hora).
	c.Push(turn.ThinkingEvent{SessionID: "s1", Label: "01-intent", Delta: "A"})
	if evs := snapshot(); len(evs) != 1 || evs[0].Delta != "A" || evs[0].Done {
		t.Fatalf("primeiro evento deveria emitir de imediato: %+v", evs)
	}

	// 2. Rajada rápida de deltas da mesma sessão fica agrupada no buffer.
	c.Push(turn.ThinkingEvent{SessionID: "s1", Label: "01-intent", Delta: "B"})
	c.Push(turn.ThinkingEvent{SessionID: "s1", Label: "01-intent", Delta: "C"})
	c.Push(turn.ThinkingEvent{SessionID: "s1", Label: "01-intent", Delta: "D"})
	if evs := snapshot(); len(evs) != 1 {
		t.Fatalf("rajada deveria aguardar janela de coalescência, vieram %d: %+v", len(evs), evs)
	}

	// 3. Done=true libera imediatamente o buffer acumulado + Done.
	c.Push(turn.ThinkingEvent{SessionID: "s1", Label: "01-intent", Delta: "E", Done: true})
	evs := snapshot()
	if len(evs) != 2 {
		t.Fatalf("esperava 2 eventos após Done, vieram %d: %+v", len(evs), evs)
	}
	if evs[1].SessionID != "s1" || evs[1].Delta != "BCDE" || !evs[1].Done {
		t.Errorf("evento coalescido + Done inesperado: %+v", evs[1])
	}

	// 4. Sessão s2 começa imediatamente; trocar para s3 drena s2 antes sem mesclar.
	c.Push(turn.ThinkingEvent{SessionID: "s2", Delta: "1"})
	c.Push(turn.ThinkingEvent{SessionID: "s2", Delta: "2"})
	c.Push(turn.ThinkingEvent{SessionID: "s2", Delta: "3"})
	c.Push(turn.ThinkingEvent{SessionID: "s3", Label: "03-plan", Delta: "X"})

	evs = snapshot()
	if len(evs) != 5 {
		t.Fatalf("esperava 5 eventos após troca de sessão, vieram %d: %+v", len(evs), evs)
	}
	if evs[2].SessionID != "s2" || evs[2].Delta != "1" {
		t.Errorf("evs[2] = %+v", evs[2])
	}
	if evs[3].SessionID != "s2" || evs[3].Delta != "23" || evs[3].Done {
		t.Errorf("evs[3] deveria drenar s2 antes de s3: %+v", evs[3])
	}
	if evs[4].SessionID != "s3" || evs[4].Label != "03-plan" || evs[4].Delta != "X" {
		t.Errorf("evs[4] deveria iniciar s3 de imediato: %+v", evs[4])
	}

	// 5. Delta subsequente de s3 dispara automaticamente ao vencer a janela.
	for len(done) > 0 {
		<-done
	}
	c.Push(turn.ThinkingEvent{SessionID: "s3", Delta: "Y"})
	c.Push(turn.ThinkingEvent{SessionID: "s3", Delta: "Z"})
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timer da coalescência não drenou s3 a tempo")
	}
	evs = snapshot()
	if len(evs) != 6 || evs[5].SessionID != "s3" || evs[5].Delta != "YZ" || evs[5].Done {
		t.Errorf("evs[5] após timer = %+v (all=%+v)", evs[len(evs)-1], evs)
	}

	c.Flush()
}
