import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { Message as GoMessage, Role, Status, ThinkingSession } from '../../bindings/github.com/Gabriel-Araujo/network_agent/internal/history/models'
import MessageBubble, { ThinkingSessionItem } from './MessageBubble'
import { Message, toUiMessages } from '../types'

describe('MessageBubble × Thinking sessions', () => {
  it('renderiza cada sessão de thinking (inclusive seguidas) em um accordion separado, recolhido e sem montar o corpo até expandir', () => {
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

    // Todas as sessões iniciam recolhidas (escondidas no accordion) e lazy:
    // o conteúdo não é parseado nem montado enquanto o painel está fechado.
    expect(html.match(/aria-expanded="false"/g)).toHaveLength(3)
    expect(html).not.toContain('aria-expanded="true"')
    expect(html).not.toContain('Primeiro raciocínio consecutivo.')
    expect(html).not.toContain('Segundo raciocínio consecutivo.')
    expect(html).not.toContain('Terceiro raciocínio sem rótulo.')
    expect(html).toContain('Resposta final ao usuário.')

    // Ao expandir individualmente, cada sessão exibe apenas o próprio conteúdo.
    const t1Html = renderToStaticMarkup(
      <ThinkingSessionItem session={message.thinking![0]} defaultExpanded />,
    )
    const t2Html = renderToStaticMarkup(
      <ThinkingSessionItem session={message.thinking![1]} defaultExpanded />,
    )
    expect(t1Html).toContain('aria-expanded="true"')
    expect(t1Html).toContain('Primeiro raciocínio consecutivo.')
    expect(t1Html).not.toContain('Segundo raciocínio consecutivo.')
    expect(t2Html).toContain('Segundo raciocínio consecutivo.')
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

  it('renderiza texto leve ao vivo durante streaming e formata como Markdown ao concluir quando expandido', () => {
    const md = '## Plano\n\n- Verificar **ASN** `65001`\n- Validar `frr.conf`'

    // Enquanto streaming e expandido: texto direto sem re-parsear Markdown a cada frame.
    const liveHtml = renderToStaticMarkup(
      <ThinkingSessionItem
        session={{ id: 't-md', content: md, streaming: true }}
        defaultExpanded
      />,
    )
    expect(liveHtml).toContain('data-thinking-live=""')
    expect(liveHtml).toContain('## Plano')
    expect(liveHtml).not.toContain('<h2')

    // Assim que conclui: formata como Markdown.
    const doneHtml = renderToStaticMarkup(
      <ThinkingSessionItem
        session={{ id: 't-md', content: md, streaming: false }}
        defaultExpanded
      />,
    )
    expect(doneHtml).not.toContain('data-thinking-live=')
    expect(doneHtml).toContain('<h2')
    expect(doneHtml).toContain('Plano')
    expect(doneHtml).toContain('<ul')
    expect(doneHtml).toContain('<strong')
    expect(doneHtml).toContain('ASN')
    expect(doneHtml).toContain('<code')
    expect(doneHtml).toContain('65001')
  })

  it('exibe sessões de thinking já produzidas mesmo quando o turno termina em erro', () => {
    const partial = { id: 't-partial', content: 'Raciocínio antes do erro.' }
    const message: Message = {
      id: 'm-err',
      role: 'agent',
      content: '',
      status: 'error',
      thinking: [partial],
      error: {
        what: 'O provedor não completou o turno',
        why: 'timeout',
        next: 'Tente de novo.',
      },
    }

    const html = renderToStaticMarkup(<MessageBubble message={message} />)

    expect(html).toContain('data-thinking-id="t-partial"')
    expect(html).toContain('O provedor não completou o turno')

    const expandedHtml = renderToStaticMarkup(
      <ThinkingSessionItem session={partial} defaultExpanded />,
    )
    expect(expandedHtml).toContain('Raciocínio antes do erro.')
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
