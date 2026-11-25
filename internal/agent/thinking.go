package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/Gabriel-Araujo/network_agent/internal/history"
	"github.com/google/uuid"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/responses"
)

// ThinkingEvent representa um delta ou o encerramento de uma sessão de
// thinking em andamento, emitido durante o streaming da resposta.
type ThinkingEvent struct {
	SessionID string
	Label     string
	Delta     string
	Done      bool
}

// ThinkingFunc recebe eventos de thinking em tempo real durante uma chamada LLM.
type ThinkingFunc func(ThinkingEvent)

// StreamResult encapsula a resposta completa, o texto final (já sem eventuais
// blocos <think> inline) e todas as sessões de thinking produzidas por uma
// chamada /v1/responses em streaming.
type StreamResult struct {
	Response *responses.Response
	Text     string
	Thinking []history.ThinkingSession
}

type streamThinkingState struct {
	id         string
	itemID     string
	label      string
	contentBuf strings.Builder
	summaryBuf strings.Builder
	hasContent bool
	emitted    bool
	done       bool
}

func (s *streamThinkingState) finalText() string {
	if c := strings.TrimSpace(s.contentBuf.String()); c != "" {
		return c
	}
	return strings.TrimSpace(s.summaryBuf.String())
}

type streamThinkingTracker struct {
	label       string
	order       []*streamThinkingState
	byItemID    map[string]*streamThinkingState
	byOutputIdx map[int64]*streamThinkingState
}

func newStreamThinkingTracker(label string) *streamThinkingTracker {
	return &streamThinkingTracker{
		label:       label,
		byItemID:    make(map[string]*streamThinkingState),
		byOutputIdx: make(map[int64]*streamThinkingState),
	}
}

func (t *streamThinkingTracker) get(itemID string, outputIndex int64) *streamThinkingState {
	if itemID != "" {
		if s, ok := t.byItemID[itemID]; ok {
			if outputIndex >= 0 {
				t.byOutputIdx[outputIndex] = s
			}
			return s
		}
	}
	if outputIndex >= 0 {
		if s, ok := t.byOutputIdx[outputIndex]; ok {
			if itemID == "" {
				return s
			}
			if s.itemID == "" {
				s.itemID = itemID
				t.byItemID[itemID] = s
				return s
			}
			// Mesmo outputIndex mas um novo itemID distinto indica outra sessão.
		}
	}
	s := &streamThinkingState{
		id:     uuid.NewString(),
		itemID: itemID,
		label:  t.label,
	}
	t.order = append(t.order, s)
	if itemID != "" {
		t.byItemID[itemID] = s
	}
	if outputIndex >= 0 {
		t.byOutputIdx[outputIndex] = s
	}
	return s
}

// ExtractReasoningText extrai o texto legível de um item `reasoning` da API
// /v1/responses. Prefere `content` (reasoning_text, usado por provedores locais
// como LM Studio/Ollama) e cai em `summary` (summary_text, usado pela OpenAI).
func ExtractReasoningText(item responses.ResponseReasoningItem) string {
	var parts []string
	for _, c := range item.Content {
		if t := strings.TrimSpace(c.Text); t != "" {
			parts = append(parts, t)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	for _, s := range item.Summary {
		if t := strings.TrimSpace(s.Text); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n")
}

// StreamResponse executa uma chamada `/v1/responses` em streaming (`stream: true`,
// sem retries silenciosos do SDK), emitindo eventos de thinking em tempo real
// para onThinking e devolvendo a resposta final e todas as sessões de thinking
// preservadas individualmente na ordem em que apareceram.
func StreamResponse(
	ctx context.Context,
	client openai.Client,
	params responses.ResponseNewParams,
	label string,
	onThinking ThinkingFunc,
) (StreamResult, error) {
	if err := ctx.Err(); err != nil {
		return StreamResult{}, err
	}

	stream := client.Responses.NewStreaming(ctx, params, option.WithMaxRetries(0))
	defer stream.Close()

	tracker := newStreamThinkingTracker(label)
	var textBuf strings.Builder
	var doneText string
	var doneItems []responses.ResponseOutputItemUnion
	var finalResp *responses.Response

	closeSession := func(s *streamThinkingState) {
		if s != nil && s.emitted && !s.done && onThinking != nil {
			onThinking(ThinkingEvent{
				SessionID: s.id,
				Label:     s.label,
				Done:      true,
			})
			s.done = true
		}
	}

	closeOpenThinking := func(except *streamThinkingState) {
		for _, s := range tracker.order {
			if s == except {
				continue
			}
			closeSession(s)
		}
	}

	flushThinking := func() []history.ThinkingSession {
		var out []history.ThinkingSession
		for _, s := range tracker.order {
			closeSession(s)
			if content := s.finalText(); content != "" {
				out = append(out, history.ThinkingSession{
					ID:      s.id,
					Label:   s.label,
					Content: content,
				})
			}
		}
		return out
	}

	for stream.Next() {
		ev := stream.Current()
		switch e := ev.AsAny().(type) {
		case responses.ResponseOutputItemAddedEvent:
			if e.Item.Type == "reasoning" {
				s := tracker.get(e.Item.ID, e.OutputIndex)
				closeOpenThinking(s)
			} else {
				closeOpenThinking(nil)
			}

		case responses.ResponseReasoningTextDeltaEvent:
			s := tracker.get(e.ItemID, e.OutputIndex)
			closeOpenThinking(s)
			s.hasContent = true
			if e.Delta != "" {
				s.contentBuf.WriteString(e.Delta)
				if onThinking != nil {
					onThinking(ThinkingEvent{
						SessionID: s.id,
						Label:     s.label,
						Delta:     e.Delta,
					})
					s.emitted = true
					s.done = false
				}
			}

		case responses.ResponseReasoningTextDoneEvent:
			s := tracker.get(e.ItemID, e.OutputIndex)
			closeOpenThinking(s)
			s.hasContent = true
			if s.contentBuf.Len() == 0 && e.Text != "" {
				s.contentBuf.WriteString(e.Text)
				if onThinking != nil {
					onThinking(ThinkingEvent{
						SessionID: s.id,
						Label:     s.label,
						Delta:     e.Text,
					})
					s.emitted = true
					s.done = false
				}
			}
			closeSession(s)

		case responses.ResponseReasoningSummaryTextDeltaEvent:
			s := tracker.get(e.ItemID, e.OutputIndex)
			closeOpenThinking(s)
			if e.Delta != "" {
				s.summaryBuf.WriteString(e.Delta)
				if !s.hasContent && onThinking != nil {
					onThinking(ThinkingEvent{
						SessionID: s.id,
						Label:     s.label,
						Delta:     e.Delta,
					})
					s.emitted = true
					s.done = false
				}
			}

		case responses.ResponseReasoningSummaryTextDoneEvent:
			s := tracker.get(e.ItemID, e.OutputIndex)
			closeOpenThinking(s)
			if s.summaryBuf.Len() == 0 && e.Text != "" {
				s.summaryBuf.WriteString(e.Text)
				if !s.hasContent && onThinking != nil {
					onThinking(ThinkingEvent{
						SessionID: s.id,
						Label:     s.label,
						Delta:     e.Text,
					})
					s.emitted = true
					s.done = false
				}
			}
			if !s.hasContent {
				closeSession(s)
			}

		case responses.ResponseOutputItemDoneEvent:
			doneItems = append(doneItems, e.Item)
			if e.Item.Type == "reasoning" {
				s := tracker.get(e.Item.ID, e.OutputIndex)
				if s.finalText() == "" {
					if extracted := ExtractReasoningText(e.Item.AsReasoning()); extracted != "" {
						s.contentBuf.WriteString(extracted)
						s.hasContent = true
						if onThinking != nil {
							onThinking(ThinkingEvent{
								SessionID: s.id,
								Label:     s.label,
								Delta:     extracted,
							})
							s.emitted = true
						}
					}
				}
				closeSession(s)
			} else {
				closeOpenThinking(nil)
			}

		case responses.ResponseTextDeltaEvent:
			closeOpenThinking(nil)
			textBuf.WriteString(e.Delta)

		case responses.ResponseTextDoneEvent:
			closeOpenThinking(nil)
			if e.Text != "" {
				doneText = e.Text
			}

		case responses.ResponseCompletedEvent:
			respCopy := e.Response
			finalResp = &respCopy

		case responses.ResponseIncompleteEvent:
			respCopy := e.Response
			finalResp = &respCopy

		case responses.ResponseFailedEvent:
			msg := strings.TrimSpace(e.Response.Error.Message)
			if msg == "" {
				msg = "resposta marcada como failed pelo provedor"
			}
			return StreamResult{Thinking: flushThinking()}, fmt.Errorf("provedor falhou no stream: %s", msg)

		case responses.ResponseErrorEvent:
			msg := strings.TrimSpace(e.Message)
			if msg == "" {
				msg = "erro de stream retornado pelo provedor"
			}
			return StreamResult{Thinking: flushThinking()}, fmt.Errorf("erro no stream do provedor: %s", msg)
		}
	}
	if err := stream.Err(); err != nil {
		return StreamResult{Thinking: flushThinking()}, err
	}

	// Fecha qualquer sessão que recebeu deltas sem um output_item.done explícito.
	thinking := flushThinking()

	if finalResp == nil {
		finalResp = &responses.Response{Output: doneItems}
	} else if len(finalResp.Output) == 0 && len(doneItems) > 0 {
		finalResp.Output = doneItems
	}

	// Fallback: provedor enviou itens `reasoning` apenas em response.completed
	// sem eventos incrementais de delta.
	if len(thinking) == 0 {
		for _, item := range finalResp.Output {
			if item.Type != "reasoning" {
				continue
			}
			content := ExtractReasoningText(item.AsReasoning())
			if content == "" {
				continue
			}
			sess := history.ThinkingSession{
				ID:      uuid.NewString(),
				Label:   label,
				Content: content,
			}
			thinking = append(thinking, sess)
			if onThinking != nil {
				onThinking(ThinkingEvent{
					SessionID: sess.ID,
					Label:     sess.Label,
					Delta:     sess.Content,
					Done:      true,
				})
			}
		}
	}

	text := finalResp.OutputText()
	if text == "" {
		if textBuf.Len() > 0 {
			text = textBuf.String()
		} else {
			text = doneText
		}
	}

	// Fallback para provedores/modelos que emitem <think>...</think> dentro do
	// próprio output_text em vez de itens `reasoning` estruturados.
	if clean, blocks := ExtractInlineThinkBlocks(text); len(blocks) > 0 {
		text = clean
		stripInlineThinkFromResponse(finalResp)
		for _, block := range blocks {
			sess := history.ThinkingSession{
				ID:      uuid.NewString(),
				Label:   label,
				Content: block,
			}
			thinking = append(thinking, sess)
			if onThinking != nil {
				onThinking(ThinkingEvent{
					SessionID: sess.ID,
					Label:     sess.Label,
					Delta:     sess.Content,
					Done:      true,
				})
			}
		}
	}

	return StreamResult{
		Response: finalResp,
		Text:     text,
		Thinking: thinking,
	}, nil
}

func stripInlineThinkFromResponse(resp *responses.Response) {
	if resp == nil {
		return
	}
	for i := range resp.Output {
		if resp.Output[i].Type != "message" {
			continue
		}
		for j := range resp.Output[i].Content {
			if resp.Output[i].Content[j].Type == "output_text" {
				clean, blocks := ExtractInlineThinkBlocks(resp.Output[i].Content[j].Text)
				if len(blocks) > 0 {
					resp.Output[i].Content[j].Text = clean
				}
			}
		}
	}
}

// ExtractInlineThinkBlocks extrai blocos `<think>...</think>` fora de cercas de
// código Markdown, devolvendo o texto limpo e cada bloco não vazio como uma
// sessão separada na ordem em que apareceram. Blocos não fechados são mantidos
// intactos para não truncar respostas que citam `<think>` em prosa.
func ExtractInlineThinkBlocks(text string) (string, []string) {
	if !strings.Contains(strings.ToLower(text), "<think>") {
		return text, nil
	}

	var out strings.Builder
	var blocks []string

	inFence := false
	var fenceChar byte
	fenceLen := 0
	inThink := false
	var thinkBuf strings.Builder
	thinkStartOutLen := 0

	// Percorre linha a linha preservando quebras de linha para respeitar cercas
	// de código Markdown (``` ou ~~~) antes de procurar tags <think>.
	i := 0
	for i < len(text) {
		lineEnd := strings.IndexByte(text[i:], '\n')
		var line string
		if lineEnd < 0 {
			line = text[i:]
			i = len(text)
		} else {
			line = text[i : i+lineEnd+1]
			i += lineEnd + 1
		}

		if !inThink {
			trimmed := strings.TrimLeft(line, " \t")
			if ch, n := fencePrefix(trimmed); n >= 3 {
				if !inFence {
					inFence = true
					fenceChar = ch
					fenceLen = n
				} else if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
					inFence = false
					fenceChar = 0
					fenceLen = 0
				}
				out.WriteString(line)
				continue
			}
			if inFence {
				out.WriteString(line)
				continue
			}
		}

		rest := line
		for len(rest) > 0 {
			lower := strings.ToLower(rest)
			if !inThink {
				idx := strings.Index(lower, "<think>")
				if idx < 0 {
					out.WriteString(rest)
					break
				}
				out.WriteString(rest[:idx])
				thinkStartOutLen = out.Len()
				thinkBuf.Reset()
				inThink = true
				rest = rest[idx+len("<think>"):]
			} else {
				idx := strings.Index(lower, "</think>")
				if idx < 0 {
					thinkBuf.WriteString(rest)
					break
				}
				thinkBuf.WriteString(rest[:idx])
				if content := strings.TrimSpace(thinkBuf.String()); content != "" {
					blocks = append(blocks, content)
				}
				thinkBuf.Reset()
				inThink = false
				rest = rest[idx+len("</think>"):]
				// Remove quebras de linha soltas logo após </think> se o texto
				// anterior estava vazio ou terminava em quebra de linha.
				if thinkStartOutLen == 0 {
					rest = strings.TrimLeft(rest, "\r\n")
				}
			}
		}
	}

	// Se um <think> nunca foi fechado, devolve o texto original intacto para o
	// trecho não fechado.
	if inThink {
		out.WriteString("<think>")
		out.WriteString(thinkBuf.String())
	}

	if len(blocks) == 0 {
		return text, nil
	}
	return strings.TrimLeft(out.String(), "\r\n"), blocks
}

func fencePrefix(s string) (byte, int) {
	if len(s) < 3 || (s[0] != '`' && s[0] != '~') {
		return 0, 0
	}
	ch := s[0]
	n := 0
	for n < len(s) && s[n] == ch {
		n++
	}
	return ch, n
}
