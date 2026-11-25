import { memo, useCallback, useEffect, useMemo, useRef } from 'react'
import { style } from '@react-spectrum/s2/style' with { type: 'macro' }
import { Message } from '../types'
import MessageBubble from './MessageBubble'
import QuestionNav from './QuestionNav'

// A Conversa (docs/FRONTEND.md, Abas e Conversas): os balões do transcript e o
// trilho de Perguntas. O estado vazio saiu daqui para o `Home`, que é a aba
// Início; a Conversa nasce no primeiro envio.

const chat = style({
  position: 'relative',
  display: 'flex',
  flexDirection: 'column',
  minHeight: 0,
  overflow: 'hidden',
})
// A div que contém as bolhas é quem rola.
const scroll = style({ flexGrow: 1, minHeight: 0, overflow: 'auto' })
const col = style({
  display: 'flex',
  flexDirection: 'column',
  gap: 20,
  width: 'full',
  // 720 px de texto mais 44 px de respiro de cada lado: o trilho de Perguntas fica no da direita.
  maxWidth: '[808px]',
  boxSizing: 'border-box',
  marginX: 'auto',
  paddingX: 44,
  paddingTop: 28,
  paddingBottom: 32,
})

const BOTTOM_THRESHOLD_PX = 80

interface ChatAreaProps {
  messages: Message[]
  isWorking: boolean
}

const ChatArea = memo(function ChatArea({ messages, isWorking }: ChatAreaProps) {
  const scrollRef = useRef<HTMLDivElement>(null)
  const bottomRef = useRef<HTMLDivElement>(null)
  const atBottomRef = useRef(true)
  const prevLenRef = useRef(messages.length)
  const prevUserRef = useRef<Message[]>([])

  const onScroll = useCallback(() => {
    const el = scrollRef.current
    if (!el) return
    atBottomRef.current = el.scrollHeight - el.scrollTop - el.clientHeight <= BOTTOM_THRESHOLD_PX
  }, [])

  useEffect(() => {
    const el = scrollRef.current
    const grew = messages.length > prevLenRef.current
    prevLenRef.current = messages.length

    if (grew) {
      atBottomRef.current = true
      bottomRef.current?.scrollIntoView({ behavior: 'smooth', block: 'end' })
      return
    }
    if (!el || !atBottomRef.current) return
    // Durante o streaming, acompanha o fim sem reiniciar animação `smooth` a cada delta.
    const target = el.scrollHeight - el.clientHeight
    if (target > el.scrollTop + 1) {
      el.scrollTop = el.scrollHeight
    }
  }, [messages, isWorking])

  // rola até uma mensagem específica (usado pelo navegador de perguntas)
  const navigateTo = useCallback((id: string) => {
    const el = scrollRef.current?.querySelector(`[data-msg-id="${id}"]`)
    el?.scrollIntoView({ behavior: 'smooth', block: 'center' })
  }, [])

  // Mantém a mesma referência enquanto a lista de perguntas do usuário não muda
  // (deltas do agente não alteram mensagens `user`).
  const userMessages = useMemo(() => {
    const next = messages.filter((m) => m.role === 'user')
    const prev = prevUserRef.current
    if (prev.length === next.length && prev.every((m, i) => m.id === next[i].id && m.content === next[i].content)) {
      return prev
    }
    prevUserRef.current = next
    return next
  }, [messages])

  return (
    <section className={chat} aria-label="Conversa">
      <div className={scroll} ref={scrollRef} onScroll={onScroll}>
        <div className={col}>
          {messages.map((m) => (
            <MessageBubble key={m.id} message={m} />
          ))}
          <div ref={bottomRef} />
        </div>
      </div>

      <QuestionNav userMessages={userMessages} onNavigate={navigateTo} />
    </section>
  )
})

export default ChatArea

