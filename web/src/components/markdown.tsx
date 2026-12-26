// lang:file-ok: no visible text
import type { ComponentProps } from 'react'
import remarkBreaks from 'remark-breaks'
import { Streamdown, defaultRehypePlugins, defaultRemarkPlugins } from 'streamdown'
import { highlighter } from '@/highlight'
import { cn } from '@/lib/utils'

type El<T extends keyof React.JSX.IntrinsicElements> = Omit<ComponentProps<T>, 'ref' | 'node'> & { node?: unknown }

/** Code blocks highlighted by Shiki (`highlight.ts`: its JavaScript regex engine, no WASM, a grammar loaded when first shown). */
const plugins = { code: highlighter }
/** Streamdown's rehype plugins minus `raw`, which would turn raw HTML into elements. */
const { raw: _raw, ...kept } = defaultRehypePlugins
interface HNode {
  type: string
  tagName?: string
  value?: string
  children?: HNode[]
}
/** A block's text ends with a newline, which its copy button would copy: pasted into a terminal, it runs the line. */
function trimCode(node: HNode): void {
  if (node.tagName === 'pre') {
    const last = node.children?.[0]?.children?.at(-1)
    if (last?.type === 'text') last.value = last.value?.replace(/\n$/, '')
  }
  node.children?.forEach(trimCode)
}
const rehypeTrimCode = () => trimCode
const rehypePlugins = [...Object.values(kept), rehypeTrimCode]

interface MdNode {
  type: string
  value?: string
  children?: MdNode[]
}
/** HTML's elements: raw HTML naming one is dropped. */
const ELEMENTS = new Set(
  'a abbr address area article aside audio b base bdi bdo blockquote body br button canvas caption cite code col colgroup data datalist dd del details dfn dialog div dl dt em embed fieldset figcaption figure footer form h1 h2 h3 h4 h5 h6 head header hgroup hr html i iframe img input ins kbd label legend li link main map mark menu meta meter nav noscript object ol optgroup option output p param picture pre progress q rp rt ruby s samp script search section select slot small source span strong style sub summary sup svg table tbody td template textarea tfoot th thead time title tr track u ul var video wbr math font center marquee frame frameset'.split(' '),
)
/** Whether raw HTML is markup to drop: a comment, a declaration, or a tag of a real element (not `<name>`, `List<String>`). */
const isMarkup = (v: string) => /^<[!?]/.test(v) || ELEMENTS.has(/^<\/?([a-zA-Z][\w-]*)/.exec(v)?.[1]?.toLowerCase() ?? '')
/**
 * Drops raw HTML from the markdown tree (Streamdown's `skipHtml` would leave it as escaped text): no tag shows. A
 * placeholder an agent wrote in angle brackets (`<repo>`) is not markup, so it stays as the text it was.
 */
function dropHtml(node: MdNode): void {
  if (!node.children) return
  node.children = node.children.flatMap((c) => (c.type !== 'html' ? [c] : isMarkup(c.value ?? '') ? [] : [{ type: 'text', value: c.value ?? '' }]))
  node.children.forEach(dropHtml)
}
const remarkDropHtml = () => dropHtml
const remarkPlugins = [...Object.values(defaultRemarkPlugins), remarkDropHtml]
/** A prompt's own line breaks (Shift+Enter) kept, as they were typed; a reply's newlines join, as in any markdown. */
const breaking = [...remarkPlugins, remarkBreaks]
const controls = { code: { copy: true, download: false }, table: false, mermaid: false } as const

/** Opens a link in the user's browser, through the main process, and only an http(s) one. */
function open(href: string | undefined) {
  if (href && /^https?:\/\//i.test(href)) window.platform?.openExternal(href)
}

const components = {
  a: ({ href, children: c }: El<'a'>) => (
    <a
      href={href}
      className="text-primary underline underline-offset-2"
      onClick={(e) => {
        e.preventDefault()
        open(href)
      }}
    >
      {c}
    </a>
  ),
  img: () => null,
  h1: ({ children: c }: El<'h1'>) => <h3 className="mt-2 text-lg font-semibold">{c}</h3>,
  h2: ({ children: c }: El<'h2'>) => <h4 className="mt-2 text-[15px] font-semibold">{c}</h4>,
  h3: ({ children: c }: El<'h3'>) => <h5 className="mt-1 font-semibold">{c}</h5>,
  h4: ({ children: c }: El<'h4'>) => <h6 className="font-semibold">{c}</h6>,
  p: ({ children: c }: El<'p'>) => <p>{c}</p>,
  strong: ({ children: c }: El<'strong'>) => <strong className="font-semibold">{c}</strong>,
  ul: ({ children: c }: El<'ul'>) => <ul className="list-disc pl-5">{c}</ul>,
  // `start` is kept: a list typed as "2. …" keeps its own numbers.
  ol: ({ children: c, start }: El<'ol'>) => (
    <ol start={start} className="list-decimal pl-5">
      {c}
    </ol>
  ),
  li: ({ children: c }: El<'li'>) => <li className="my-0.5">{c}</li>,
  blockquote: ({ children: c }: El<'blockquote'>) => <blockquote className="border-l-2 pl-3 text-muted-foreground">{c}</blockquote>,
  hr: () => <hr className="my-2" />,
  inlineCode: ({ children: c }: El<'code'>) => <code className="rounded bg-surface px-1 font-mono text-[0.9em]">{c}</code>,
  table: ({ children: c }: El<'table'>) => <table className="w-full border-collapse text-[13px] tabular-nums">{c}</table>,
  th: ({ children: c }: El<'th'>) => <th className="border px-2 py-1 text-left font-semibold">{c}</th>,
  td: ({ children: c }: El<'td'>) => <td className="border px-2 py-1">{c}</td>,
}

/**
 * Markdown, as agents write it: replies, prompts, plans and reports. Streamdown renders it, so a reply cut mid-way
 * (an open code fence, a half-written list) still reads right. Raw HTML is dropped (not rendered, not escaped into
 * the page), images aren't loaded (the page's CSP allows none from outside), and a link opens in the user's browser,
 * through the main process, never in the app's own window.
 */
export function Markdown({ children, className, breaks }: { children: string; className?: string; /** Keep each line break (a prompt someone typed). */ breaks?: boolean }) {
  return (
    <Streamdown
      className={cn('flex flex-col gap-2 text-sm leading-relaxed break-words [&_pre]:font-mono [&_pre]:text-[13px]', className)}
      skipHtml
      rehypePlugins={rehypePlugins}
      remarkPlugins={breaks ? breaking : remarkPlugins}
      mode="static"
      lineNumbers={false}
      plugins={plugins}
      controls={controls}
      components={components}
    >
      {children}
    </Streamdown>
  )
}
