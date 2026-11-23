import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { Message as GoMessage, Role, Status, ThinkingSession } from '../../bindings/github.com/Gabriel-Araujo/network_agent/internal/history/models'
import MessageBubble from './MessageBubble'
import { Message, toUiMessages } from '../types'

describe('MessageBubble × Thinking sessions', () => {
  it('renderiza cada sessão de thinking (inclusive seguidas) em um accordion separado e recolhido por padrão', () => {
    const message: Message = {
      id: 'm1',
      role: 'agent',
      content: 'Resposta final ao usuário.',
      status: 'done',
      subagent: 'builder',
      thinking: [
        { id: 't1', label: '01-intent', content: 'Primeiro raciocínio consecutivo.' },
        { id: 't2', label: '03-plan', content: 'Segundo raciocínio consecutivo.' },
        { id: 't3', content: 'Terceiro raciocínio sem rótulo.' },
      ],
    }

    const html = renderToStaticMarkup(<MessageBubble message={message} />)

    // Três accordions independentes — nenhum mesclado.
    expect(html.match(/data-thinking-id=/g)).toHaveLength(3)
    expect(html).toContain('data-thinking-id="t1"')
    expect(html).toContain('data-thinking-id="t2"')
    expect(html).toContain('data-thinking-id="t3"')

    // Rótulos com e sem stage label.
    expect(html).toContain('Thinking · 01-intent')
    expect(html).toContain('Thinking · 03-plan')
    expect(html).toContain('>Thinking<')

    // Todas as sessões iniciam recolhidas (escondidas no accordion).
    expect(html.match(/aria-expanded="false"/g)).toHaveLength(3)
    expect(html).not.toContain('aria-expanded="true"')

    // Conteúdo de cada sessão está no respectivo painel (sem misturar na resposta).
    expect(html).toContain('Primeiro raciocínio consecutivo.')
    expect(html).toContain('Segundo raciocínio consecutivo.')
    expect(html).toContain('Terceiro raciocínio sem rótulo.')
    expect(html).toContain('Resposta final ao usuário.')
  })

  it('mostra explicitamente quando o thinking está em execução e quando parou, sem duplicar o indicador Trabalhando', () => {
    const runningMessage: Message = {
      id: 'live-1',
      role: 'agent',
      content: '',
      status: 'streaming',
      thinking: [
        { id: 't1', content: 'Sessão encerrada.', streaming: false },
        { id: 't2', content: 'Pensando agora...', streaming: true },
      ],
    }

    const runningHtml = renderToStaticMarkup(<MessageBubble message={runningMessage} />)

    expect(runningHtml.match(/data-thinking-state="running"/g)).toHaveLength(1)
    expect(runningHtml.match(/data-thinking-state="done"/g)).toHaveLength(1)
    expect(runningHtml).toContain('Pensando…')
    expect(runningHtml).toContain('Concluído')
    expect(runningHtml.match(/aria-label="Pensando"/g)).toHaveLength(1)
    expect(runningHtml.match(/aria-expanded="false"/g)).toHaveLength(2)
    // Enquanto há uma sessão de thinking rodando, não mostra o spinner duplicado "Trabalhando".
    expect(runningHtml).not.toContain('Trabalhando')

    // Assim que o thinking para (mas a resposta ainda está em streaming sem texto),
    // todas as sessões ficam como "Concluído" e o indicador "Trabalhando" reaparece.
    const stoppedMessage: Message = {
      ...runningMessage,
      thinking: [
        { id: 't1', content: 'Sessão encerrada.', streaming: false },
        { id: 't2', content: 'Pensou e parou.', streaming: false },
      ],
    }

    const stoppedHtml = renderToStaticMarkup(<MessageBubble message={stoppedMessage} />)

    expect(stoppedHtml).not.toContain('data-thinking-state="running"')
    expect(stoppedHtml).not.toContain('Pensando…')
    expect(stoppedHtml.match(/data-thinking-state="done"/g)).toHaveLength(2)
    expect(stoppedHtml).toContain('Trabalhando')
  })

  it('formata o conteúdo de thinking como Markdown', () => {
    const message: Message = {
      id: 'm2',
      role: 'agent',
      content: 'Resposta normal.',
      status: 'done',
      thinking: [
        {
          id: 't-md',
          content: '## Plano\n\n- Verificar **ASN** `65001`\n- Validar `frr.conf`',
        },
      ],
    }

    const html = renderToStaticMarkup(<MessageBubble message={message} />)

    expect(html).toContain('<h2')
    expect(html).toContain('Plano')
    expect(html).toContain('<ul')
    expect(html).toContain('<strong')
    expect(html).toContain('ASN')
    expect(html).toContain('<code')
    expect(html).toContain('65001')
  })

  it('exibe sessões de thinking já produzidas mesmo quando o turno termina em erro', () => {
    const message: Message = {
      id: 'm-err',
      role: 'agent',
      content: '',
      status: 'error',
      thinking: [{ id: 't-partial', content: 'Raciocínio antes do erro.' }],
      error: {
        what: 'O provedor não completou o turno',
        why: 'timeout',
        next: 'Tente de novo.',
      },
    }

    const html = renderToStaticMarkup(<MessageBubble message={message} />)

    expect(html).toContain('data-thinking-id="t-partial"')
    expect(html).toContain('Raciocínio antes do erro.')
    expect(html).toContain('O provedor não completou o turno')
  })

  it('não renderiza accordions de thinking quando a mensagem não tem sessões', () => {
    const message: Message = {
      id: 'm-clean',
      role: 'agent',
      content: 'Sem thinking.',
      status: 'done',
    }

    const html = renderToStaticMarkup(<MessageBubble message={message} />)

    expect(html).not.toContain('data-thinking-id=')
  })
})

describe('toUiMessages × Thinking sessions', () => {
  it('preserva todas as sessões de thinking na projeção do histórico', () => {
    const disk = [
      new GoMessage({
        id: 'u1',
        role: Role.RoleUser,
        content: 'Configure BGP',
        status: Status.StatusDone,
      }),
      new GoMessage({
        id: 'a1',
        role: Role.RoleAgent,
        content: 'Configuração pronta.',
        status: Status.StatusDone,
        thinking: [
          new ThinkingSession({ id: 's1', label: '01-intent', content: 'Analisando ASN' }),
          new ThinkingSession({ id: 's2', content: 'Revisando prefixos' }),
        ],
      }),
    ]

    const ui = toUiMessages(disk)
    expect(ui[0].thinking).toBeUndefined()
    expect(ui[1].thinking).toEqual([
      { id: 's1', label: '01-intent', content: 'Analisando ASN' },
      { id: 's2', content: 'Revisando prefixos' },
    ])
  })
})
