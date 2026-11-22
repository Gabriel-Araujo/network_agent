package agents

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	agentapi "github.com/Gabriel-Araujo/network_agent/internal/agent"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/packages/respjson"
	"github.com/openai/openai-go/v3/responses"
)

// StageMessage representa uma mensagem trocada em um Stage `executor: llm`.
type StageMessage struct {
	Role    string // "system", "user" ou "assistant"
	Content string
}

// StageLLMResponse encapsula o texto e a telemetria de uso retornados por uma
// chamada pura ao provedor LLM (sem tools).
type StageLLMResponse struct {
	Text  string
	Usage responses.ResponseUsage
}

// StageLLMCaller executa uma chamada pura ao provedor LLM (sem tools) para um
// Stage. Costura injetável para testes unitários offline.
type StageLLMCaller func(ctx context.Context, messages []StageMessage) (StageLLMResponse, error)

// NewResponsesLLMCaller cria um StageLLMCaller que invoca Client.Responses.New
// (`/responses`) com Tools: nil e Temperature: 0, honrando ctx.Done().
func NewResponsesLLMCaller(client openai.Client, model string) StageLLMCaller {
	model = strings.TrimSpace(model)
	return func(ctx context.Context, messages []StageMessage) (StageLLMResponse, error) {
		if err := ctx.Err(); err != nil {
			return StageLLMResponse{}, err
		}
		if model == "" {
			return StageLLMResponse{}, fmt.Errorf("agents: nome do modelo LLM vazio")
		}

		items := make([]responses.ResponseInputItemUnionParam, 0, len(messages))
		for _, m := range messages {
			role := responses.EasyInputMessageRoleUser
			switch strings.ToLower(strings.TrimSpace(m.Role)) {
			case "system":
				role = responses.EasyInputMessageRoleSystem
			case "assistant":
				role = responses.EasyInputMessageRoleAssistant
			}
			items = append(items, responses.ResponseInputItemParamOfMessage(m.Content, role))
		}

		resp, err := client.Responses.New(ctx, responses.ResponseNewParams{
			Model:       model,
			Input:       responses.ResponseNewParamsInputUnion{OfInputItemList: items},
			Tools:       nil,
			Temperature: openai.Float(0),
		})
		if err != nil {
			return StageLLMResponse{}, err
		}

		return StageLLMResponse{
			Text:  resp.OutputText(),
			Usage: resp.Usage,
		}, nil
	}
}

// NewAgentLLMCaller constrói um StageLLMCaller a partir de um internal/agent.Agent,
// usando seu Client e ModelName sem ferramentas (Tools: nil).
func NewAgentLLMCaller(ag *agentapi.Agent) StageLLMCaller {
	if ag == nil {
		return func(ctx context.Context, _ []StageMessage) (StageLLMResponse, error) {
			if err := ctx.Err(); err != nil {
				return StageLLMResponse{}, err
			}
			return StageLLMResponse{}, fmt.Errorf("agents: cliente LLM nulo")
		}
	}
	return NewResponsesLLMCaller(ag.Client, ag.ModelName)
}

// SumUsage acumula dois ResponseUsage preservando as flags JSON.*.Valid para
// que projectUsage na UI nunca perca a distinção entre "não reportado" e zero.
func SumUsage(a, b responses.ResponseUsage) responses.ResponseUsage {
	var out responses.ResponseUsage

	out.InputTokens = a.InputTokens + b.InputTokens
	if a.JSON.InputTokens.Valid() || b.JSON.InputTokens.Valid() {
		out.JSON.InputTokens = respjson.NewField(strconv.FormatInt(out.InputTokens, 10))
	}

	out.OutputTokens = a.OutputTokens + b.OutputTokens
	if a.JSON.OutputTokens.Valid() || b.JSON.OutputTokens.Valid() {
		out.JSON.OutputTokens = respjson.NewField(strconv.FormatInt(out.OutputTokens, 10))
	}

	out.TotalTokens = a.TotalTokens + b.TotalTokens
	if a.JSON.TotalTokens.Valid() || b.JSON.TotalTokens.Valid() {
		out.JSON.TotalTokens = respjson.NewField(strconv.FormatInt(out.TotalTokens, 10))
	}

	return out
}

// MaxContextPeak atualiza o pico de InputTokens observado entre chamadas LLM.
func MaxContextPeak(current int64, u responses.ResponseUsage) int64 {
	if u.InputTokens > current {
		return u.InputTokens
	}
	return current
}
