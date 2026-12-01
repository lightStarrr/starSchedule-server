import { useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link } from 'react-router'
import { toast } from 'sonner'
import {
  ImagePlusIcon,
  SendIcon,
  SquareIcon,
  Trash2Icon,
  WandSparklesIcon,
  XIcon,
} from 'lucide-react'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { Field, FieldDescription, FieldGroup, FieldLabel } from '@/components/ui/field'
import { ScrollArea } from '@/components/ui/scroll-area'
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Separator } from '@/components/ui/separator'
import { Textarea } from '@/components/ui/textarea'
import { PageHeader } from '@/components/page-header'
import { api, errorMessage } from '@/lib/api'
import { formatNumber } from '@/lib/format'
import { streamPlayground, type ChatMessage, type ContentPart } from '@/lib/stream'
import type { CatalogResponse } from '@/lib/types'

const ALLOWED_IMAGE_TYPES = new Set(['image/jpeg', 'image/png', 'image/webp', 'image/gif'])
const MAX_IMAGES = 5
const MAX_IMAGE_BYTES = 4 * 1024 * 1024

interface PendingImage {
  id: string
  name: string
  url: string
}

function countMessageImages(msgs: ChatMessage[]): number {
  let count = 0
  for (const m of msgs) {
    if (Array.isArray(m.content)) {
      for (const p of m.content) {
        if (p.type === 'image_url') count += 1
      }
    }
  }
  return count
}

function MessageBody({ content }: { content: ChatMessage['content'] }) {
  if (typeof content === 'string') {
    return <p className="whitespace-pre-wrap text-sm leading-relaxed">{content}</p>
  }
  const images = content.filter(
    (p): p is Extract<ContentPart, { type: 'image_url' }> => p.type === 'image_url',
  )
  const texts = content
    .filter((p): p is Extract<ContentPart, { type: 'text' }> => p.type === 'text')
    .map((p) => p.text)
    .join('\n')
  return (
    <div className="flex flex-col gap-2">
      {images.length > 0 ? (
        <div className="flex flex-wrap gap-2">
          {images.map((img, idx) => (
            <img
              key={idx}
              src={img.image_url.url}
              alt={`附件图片 ${idx + 1}`}
              className="max-h-40 max-w-48 rounded-md border object-contain"
            />
          ))}
        </div>
      ) : null}
      {texts ? <p className="whitespace-pre-wrap text-sm leading-relaxed">{texts}</p> : null}
    </div>
  )
}

interface Usage {
  prompt_tokens: number
  completion_tokens: number
  total_tokens: number
  estimated: boolean
}

export function PlaygroundPage() {
  const settings = useQuery({
    queryKey: ['settings'],
    queryFn: () => api<{ effective: Record<string, number | string> }>('/admin/settings'),
  })

  const catalog = useQuery({
    queryKey: ['ai', 'catalog'],
    queryFn: () => api<CatalogResponse>('/admin/ai/catalog'),
  })

  const items = catalog.data?.items ?? []
  const [modelKey, setModelKey] = useState('')

  // 默认选后台「当前启用」的模型，没有则取第一个可用的
  useEffect(() => {
    if (modelKey) return
    const preferred = catalog.data?.active.alias
    if (preferred && items.some((item) => item.alias === preferred)) {
      setModelKey(preferred)
    } else if (items.length > 0) {
      setModelKey(items[0].alias)
    }
  }, [catalog.data, items, modelKey])

  const [messages, setMessages] = useState<ChatMessage[]>([])
  const selected = items.find((item) => item.alias === modelKey)
  // 后端未返回思考能力时按「未检测」处理，避免误显示为不支持
  const reasoningMode = selected?.reasoning_mode ?? 'unknown'
  const visionMode = selected?.vision_mode ?? 'unknown'
  const globalEffort = String(settings.data?.effective?.['ai.reasoning_effort'] ?? '')
  const [input, setInput] = useState('')
  const [pendingImages, setPendingImages] = useState<PendingImage[]>([])
  const [draft, setDraft] = useState('')
  const [streaming, setStreaming] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [usage, setUsage] = useState<Usage | null>(null)
  const [firstTokenMs, setFirstTokenMs] = useState<number | null>(null)
  const [elapsedMs, setElapsedMs] = useState<number | null>(null)
  // 空串表示不指定，交给模型默认档位
  const [effort, setEffort] = useState('')

  const abortRef = useRef<AbortController | null>(null)
  const bottomRef = useRef<HTMLDivElement | null>(null)
  const fileInputRef = useRef<HTMLInputElement | null>(null)

  useEffect(() => {
    bottomRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [messages, draft])

  useEffect(() => () => abortRef.current?.abort(), [])

  const appendFiles = (fileList: FileList | File[]) => {
    const files = Array.from(fileList)
    if (files.length === 0) return
    const usedSlots = countMessageImages(messages) + pendingImages.length
    let remaining = MAX_IMAGES - usedSlots
    if (remaining <= 0) {
      toast.error(`单次对话最多附带 ${MAX_IMAGES} 张图片`)
      return
    }

    for (const file of files) {
      if (remaining <= 0) {
        toast.error(`最多还可添加的张数已满（上限 ${MAX_IMAGES} 张）`)
        break
      }
      if (!ALLOWED_IMAGE_TYPES.has(file.type)) {
        toast.error(`${file.name} 格式不支持，仅限 JPEG / PNG / WebP / GIF`)
        continue
      }
      if (file.size > MAX_IMAGE_BYTES) {
        toast.error(`${file.name} 超过 4 MiB 上限，请压缩后重试`)
        continue
      }
      remaining -= 1
      const reader = new FileReader()
      reader.onload = () => {
        const url = typeof reader.result === 'string' ? reader.result : ''
        if (!url) return
        setPendingImages((prev) => [
          ...prev,
          { id: `${Date.now()}-${Math.random().toString(36).slice(2)}`, name: file.name || 'image', url },
        ])
      }
      reader.readAsDataURL(file)
    }
  }

  const send = async () => {
    const content = input.trim()
    if ((!content && pendingImages.length === 0) || streaming || !selected || catalog.isError) return

    const messageContent: ChatMessage['content'] =
      pendingImages.length > 0
        ? [
            ...(content ? [{ type: 'text' as const, text: content }] : []),
            ...pendingImages.map((img) => ({
              type: 'image_url' as const,
              image_url: { url: img.url },
            })),
          ]
        : content

    const nextMessages: ChatMessage[] = [...messages, { role: 'user', content: messageContent }]
    setMessages(nextMessages)
    setInput('')
    setPendingImages([])
    setDraft('')
    setError(null)
    setUsage(null)
    setFirstTokenMs(null)
    setElapsedMs(null)
    setStreaming(true)

    const controller = new AbortController()
    abortRef.current = controller
    const started = performance.now()
    let text = ''

    try {
      await streamPlayground(
        { messages: nextMessages, model: modelKey, reasoning_effort: reasoningMode === 'effort' && selected?.reasoning_efforts?.includes(effort) ? effort : undefined },
        {
          onDelta: (delta) => {
            text += delta
            setDraft(text)
            setFirstTokenMs((value) => value ?? Math.round(performance.now() - started))
          },
          onUsage: (value) => setUsage(value),
          onError: (err) => setError(`${err.message}（${err.code}）`),
        },
        controller.signal,
      )
    } catch (err) {
      if (!controller.signal.aborted) {
        setError(err instanceof Error ? err.message : '请求失败')
      }
    } finally {
      setElapsedMs(Math.round(performance.now() - started))
      setStreaming(false)
      abortRef.current = null
      if (text) {
        setMessages((prev) => [...prev, { role: 'assistant', content: text }])
      }
      setDraft('')
    }
  }

  const stop = () => {
    abortRef.current?.abort()
  }

  // 模型被删除/停用后，下拉选中项可能失效，自动回落到第一个可用模型
  useEffect(() => {
    if (modelKey && !items.some((item) => item.alias === modelKey)) {
      setModelKey(items[0]?.alias ?? '')
    }
  }, [items, modelKey])


  return (
    <>
      <PageHeader
        title="AI 试跑"
        description="选定模型直接打对应供应商，用来验证密钥、模型与流式链路。不占用设备配额。"
      />

      {catalog.isError ? <Alert variant="destructive"><AlertTitle>模型加载失败</AlertTitle><AlertDescription>{errorMessage(catalog.error)}<Button size="sm" variant="outline" onClick={() => void catalog.refetch()}>重试</Button></AlertDescription></Alert> : items.length === 0 && !catalog.isLoading ? (
        <Alert>
          <WandSparklesIcon />
          <AlertTitle>还没有可用的模型</AlertTitle>
          <AlertDescription>
            先到
            <Link to="/ai/providers" className="mx-1 underline underline-offset-4">
              供应商
            </Link>
            添加上游并启用模型，然后回到这里试跑。
          </AlertDescription>
        </Alert>
      ) : null}

      <div className="grid gap-4 lg:grid-cols-[minmax(0,1fr)_300px]">
        <Card className="flex min-h-[520px] flex-col">
          <CardHeader>
            <CardTitle>对话</CardTitle>
            <CardDescription>流式输出，可随时中断</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-1 flex-col gap-3">
            <ScrollArea className="h-[320px] rounded-lg border bg-muted/20 p-3">
              {messages.length === 0 && !draft ? (
                <p className="py-10 text-center text-sm text-muted-foreground">
                  输入一句话试试，例如「帮我把周三的高数挪到周五」。
                </p>
              ) : (
                <div className="flex flex-col gap-4">
                  {messages.map((message, index) => (
                    <div key={index} className="flex flex-col gap-1">
                      <span className="text-xs font-medium text-muted-foreground">
                        {message.role === 'user' ? '你' : '助手'}
                      </span>
                      <MessageBody content={message.content} />
                    </div>
                  ))}
                  {draft ? (
                    <div className="flex flex-col gap-1">
                      <span className="text-xs font-medium text-muted-foreground">助手</span>
                      <p className="whitespace-pre-wrap text-sm leading-relaxed">{draft}</p>
                    </div>
                  ) : null}
                  <div ref={bottomRef} />
                </div>
              )}
            </ScrollArea>

            {error ? (
              <Alert variant="destructive">
                <AlertTitle>生成失败</AlertTitle>
                <AlertDescription>{error}</AlertDescription>
              </Alert>
            ) : null}

            <div className="flex flex-col gap-2">
              {pendingImages.length > 0 ? (
                <div className="flex flex-wrap gap-2 rounded-lg border bg-muted/20 p-2">
                  {pendingImages.map((img) => (
                    <div key={img.id} className="relative">
                      <img
                        src={img.url}
                        alt={img.name}
                        className="h-16 w-16 rounded-md border object-cover"
                      />
                      <button
                        type="button"
                        aria-label={`移除 ${img.name}`}
                        onClick={() =>
                          setPendingImages((prev) => prev.filter((item) => item.id !== img.id))
                        }
                        className="absolute -top-1.5 -right-1.5 flex size-5 items-center justify-center rounded-full border bg-background text-muted-foreground shadow-sm hover:text-foreground"
                      >
                        <XIcon className="size-3" />
                      </button>
                    </div>
                  ))}
                </div>
              ) : null}
              <Textarea
                value={input}
                onChange={(event) => setInput(event.target.value)}
                placeholder="输入消息，Ctrl + Enter 发送（支持粘贴或上传图片）"
                className="min-h-20 resize-none"
                onPaste={(event) => {
                  const items = Array.from(event.clipboardData?.items ?? [])
                  const imageFiles = items
                    .filter((item) => item.kind === 'file' && item.type.startsWith('image/'))
                    .map((item) => item.getAsFile())
                    .filter((file): file is File => file !== null)
                  if (imageFiles.length > 0) {
                    event.preventDefault()
                    appendFiles(imageFiles)
                  }
                }}
                onKeyDown={(event) => {
                  if ((event.metaKey || event.ctrlKey) && event.key === 'Enter') {
                    event.preventDefault()
                    void send()
                  }
                }}
              />
              <input
                ref={fileInputRef}
                type="file"
                accept="image/jpeg,image/png,image/webp,image/gif"
                multiple
                className="hidden"
                onChange={(event) => {
                  if (event.target.files) appendFiles(event.target.files)
                  event.target.value = ''
                }}
              />
              <div className="flex items-center gap-2">
                <Button
                  size="sm"
                  onClick={() => void send()}
                  disabled={
                    streaming ||
                    (!input.trim() && pendingImages.length === 0) ||
                    !selected ||
                    catalog.isError
                  }
                >
                  <SendIcon data-icon="inline-start" />
                  发送
                </Button>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={streaming || !selected || visionMode === 'none'}
                  onClick={() => fileInputRef.current?.click()}
                >
                  <ImagePlusIcon data-icon="inline-start" />
                  图片
                </Button>
                <Button variant="outline" size="sm" onClick={stop} disabled={!streaming}>
                  <SquareIcon data-icon="inline-start" />
                  中断
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  className="ml-auto"
                  onClick={() => {
                    setMessages([])
                    setPendingImages([])
                    setDraft('')
                    setUsage(null)
                    setFirstTokenMs(null)
                    setElapsedMs(null)
                    setError(null)
                  }}
                  disabled={streaming}
                >
                  <Trash2Icon data-icon="inline-start" />
                  清空
                </Button>
              </div>
            </div>
          </CardContent>
        </Card>

        <div className="contents lg:flex lg:min-w-0 lg:flex-col lg:gap-4">
          <Card size="sm" className="order-last lg:order-first">
            <CardHeader>
              <CardTitle>本次指标</CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col gap-2 text-sm">
              <div className="flex items-center justify-between">
                <span className="text-muted-foreground">首字延迟</span>
                <span className="tabular-nums">
                  {firstTokenMs === null ? '—' : `${firstTokenMs} ms`}
                </span>
              </div>
              <div className="flex items-center justify-between">
                <span className="text-muted-foreground">总耗时</span>
                <span className="tabular-nums">{elapsedMs === null ? '—' : `${elapsedMs} ms`}</span>
              </div>
              <Separator />
              <div className="flex items-center justify-between">
                <span className="text-muted-foreground">输入 tokens</span>
                <span className="tabular-nums">{formatNumber(usage?.prompt_tokens)}</span>
              </div>
              <div className="flex items-center justify-between">
                <span className="text-muted-foreground">输出 tokens</span>
                <span className="tabular-nums">{formatNumber(usage?.completion_tokens)}</span>
              </div>
              <div className="flex items-center justify-between">
                <span className="text-muted-foreground">总计</span>
                <div className="flex items-center gap-2">
                  {usage?.estimated ? <Badge variant="outline">估算</Badge> : null}
                  <span className="tabular-nums">{formatNumber(usage?.total_tokens)}</span>
                </div>
              </div>
            </CardContent>
          </Card>

          <Card size="sm" className="order-first lg:order-last">
            <CardHeader>
              <CardTitle>参数</CardTitle>
              <CardDescription>仅影响本次试跑</CardDescription>
            </CardHeader>
            <CardContent>
              <FieldGroup>
                <Field>
                  <FieldLabel>模型</FieldLabel>
                  <Select
                    value={modelKey}
                    onValueChange={(value) => { setModelKey(value ?? ''); setEffort('') }}
                    disabled={streaming}
                    items={items.map((item) => ({
                      value: item.alias,
                      label: `${item.display_name}（${item.provider_name}）`,
                    }))}
                  >
                    <SelectTrigger className="w-full">
                      <SelectValue placeholder="选择模型" />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        {items.map((item) => (
                          <SelectItem key={item.alias} value={item.alias}>
                            {item.display_name}（{item.provider_name}）
                          </SelectItem>
                        ))}
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                  <FieldDescription>
                    仅影响本次试跑；客户端默认使用
                    {catalog.data?.active.alias || '未设置'}
                  </FieldDescription>
                </Field>

                <Field>
                  <FieldLabel>思考强度</FieldLabel>
                  {reasoningMode === 'effort' ? (
                    <Select
                      value={effort || '__default__'}
                      disabled={streaming}
                      onValueChange={(value) => setEffort(value === '__default__' ? '' : (value ?? ''))}
                      items={[
                        { value: '__default__', label: `默认（${globalEffort || '不指定'}）` },
                        ...(selected?.reasoning_efforts ?? []).map((item) => ({ value: item, label: item })),
                      ]}
                    >
                      <SelectTrigger className="w-full">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          <SelectItem value="__default__">
                            默认（{globalEffort || '不指定'}）
                          </SelectItem>
                          {(selected?.reasoning_efforts ?? []).map((item) => (
                            <SelectItem key={item} value={item}>
                              {item}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                  ) : (
                    <FieldDescription>
                      {reasoningMode === 'fixed'
                        ? '该模型固定带思考，无法调整强度。'
                        : reasoningMode === 'unknown'
                          ? '尚未检测该模型的思考能力，可在模型页点「检测」。'
                          : '该模型不支持设置思考强度。'}
                    </FieldDescription>
                  )}
                </Field>

                <Field>
                  <FieldLabel>识图能力</FieldLabel>
                  <FieldDescription>
                    {visionMode === 'supported'
                      ? '支持图片理解，可点击「图片」或直接粘贴截图测试（单张 ≤4 MiB，单次对话最多 5 张）。'
                      : visionMode === 'none'
                        ? '该模型不支持识图，如中转实际支持可在模型页手动标记。'
                        : '尚未检测该模型的识图能力，也可直接附带图片发送测试。'}
                  </FieldDescription>
                </Field>
              </FieldGroup>
            </CardContent>
          </Card>
        </div>
      </div>
    </>
  )
}
