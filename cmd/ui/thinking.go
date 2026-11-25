package main

import (
	"strings"
	"sync"
	"time"

	"github.com/Gabriel-Araujo/network_agent/internal/turn"
)

// thinkingFlushInterval limita a frequência de eventos `agent:thinking` enviados
// pela ponte Wails -> WebView2 durante o streaming de raciocínio. Sem coalescência,
// modelos locais/rápidos emitem 50–200+ deltas por segundo e saturam o IPC e a
// thread principal da UI. 60 ms (~16 atualizações/s) mantém o texto fluido quando
// o usuário expande o bloco ao vivo sem inundar a ponte.
const thinkingFlushInterval = 60 * time.Millisecond

// thinkingCoalescer agrupa deltas consecutivos de uma mesma sessão de Thinking
// dentro de `interval`, preservando:
//   - emissão imediata do primeiro evento de cada sessão (o cabeçalho "Pensando…"
//     aparece sem atraso);
//   - emissão imediata ao trocar de sessão (sessões distintas nunca são mescladas);
//   - emissão imediata quando Done == true (transição instantânea para "Concluído").
type thinkingCoalescer struct {
	interval time.Duration
	emit     func(turn.ThinkingEvent)

	mu           sync.Mutex
	emitted      map[string]bool
	hasPending   bool
	pending      turn.ThinkingEvent
	pendingDelta strings.Builder
	timer        *time.Timer
	timerGen     uint64
}

func newThinkingCoalescer(interval time.Duration, emit func(turn.ThinkingEvent)) *thinkingCoalescer {
	return &thinkingCoalescer{
		interval: interval,
		emit:     emit,
		emitted:  make(map[string]bool),
	}
}

func (c *thinkingCoalescer) Push(ev turn.ThinkingEvent) {
	if c == nil || c.emit == nil || ev.SessionID == "" {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.interval <= 0 {
		c.emit(ev)
		return
	}

	// Mudança de sessão: drena a sessão anterior antes de iniciar a nova.
	if c.hasPending && c.pending.SessionID != ev.SessionID {
		c.flushLocked()
	}

	// Primeiro evento desta sessão: emite na hora para mostrar "Pensando…"
	// (ou já "Concluído" quando Done == true) sem aguardar a janela.
	if !c.emitted[ev.SessionID] {
		c.emitted[ev.SessionID] = true
		c.emit(ev)
		return
	}

	// Acumula no buffer pendente da sessão atual.
	if !c.hasPending {
		c.pending = turn.ThinkingEvent{
			SessionID: ev.SessionID,
			Label:     ev.Label,
		}
		c.pendingDelta.Reset()
		c.hasPending = true
	} else if ev.Label != "" {
		c.pending.Label = ev.Label
	}
	if ev.Delta != "" {
		c.pendingDelta.WriteString(ev.Delta)
	}
	if ev.Done {
		c.pending.Done = true
		c.flushLocked()
		return
	}

	if c.timer == nil {
		c.timerGen++
		gen := c.timerGen
		c.timer = time.AfterFunc(c.interval, func() {
			c.flushIfGen(gen)
		})
	}
}

// Flush envia imediatamente qualquer delta pendente e cancela o timer ativo.
// Deve ser chamado ao final do turno, antes de `agent:token`/`agent:done`.
func (c *thinkingCoalescer) Flush() {
	if c == nil || c.emit == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flushLocked()
}

func (c *thinkingCoalescer) flushIfGen(gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.timerGen {
		return
	}
	c.flushLocked()
}

func (c *thinkingCoalescer) flushLocked() {
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.timerGen++
	if !c.hasPending {
		return
	}
	ev := c.pending
	ev.Delta = c.pendingDelta.String()
	c.pending = turn.ThinkingEvent{}
	c.pendingDelta.Reset()
	c.hasPending = false
	c.emit(ev)
}
