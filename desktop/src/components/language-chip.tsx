import { Languages } from 'lucide-react'
import { setLanguage } from '@/actions'
import { useApp, useHostState } from '@/context'
import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { refusal } from '@/models'
import { Button } from '@/components/ui/button'
import { ActionMenu, type MenuEntry } from '@/components/ui/menu'
import { LANGUAGES, dictationDefault, languageName, languageShort } from '@/language'

/**
 * The composer's language chip: the language the user dictates in for this chat. `own` is the language set for it (empty:
 * it follows its run's, then the host's `transcribe.dictation_language`, `inherited`); a pick is stored with the agent
 * (or, in a draft, with the agent once the first message starts it), so the next dictation and a run's other chats follow.
 */
export function LanguageChip({ own, inherited, disabled, onPick }: { own: string; inherited: string; disabled?: boolean; onPick: (code: string) => void }) {
  const shown = own || inherited
  const entries: MenuEntry[] = [
    { heading: 'Dictation language' },
    { label: `Default (${languageName(inherited)})`, checked: !own, onSelect: () => onPick('') },
    ...LANGUAGES.map((l): MenuEntry => ({ label: l.label, hint: l.code === 'auto' ? undefined : l.code, checked: own === l.code, onSelect: () => onPick(l.code) })),
  ]
  return (
    <ActionMenu
      side="top"
      entries={entries}
      trigger={
        <Button
          type="button"
          size="sm"
          variant="ghost"
          className="h-8 gap-1 px-2 text-xs"
          aria-label={`Dictation language: ${languageName(shown)}`}
          title={`You dictate in ${languageName(shown)}${own ? '' : ' (the default)'}: click to change`}
          disabled={disabled}
        >
          <Languages className="size-3.5" />
          {languageShort(shown)}
        </Button>
      }
    />
  )
}

/** The chip of a live agent's composer: its language comes from the host (its own, its run's, the dictation default), a pick is stored with the agent. */
export function DictationLanguage({ host, agent, disabled }: { host: HostRuntime; agent: Agent; disabled?: boolean }) {
  const app = useApp()
  const runLanguage = useHostState(host, (s) => s.runs[agent.runId]?.language ?? '')
  const hostDefault = useHostState(host, (s) => dictationDefault(s.settings))
  return (
    <LanguageChip
      own={agent.language}
      inherited={runLanguage || hostDefault}
      disabled={disabled}
      onPick={(code) => void setLanguage(host.client, { agent: agent.id }, code).catch((e: unknown) => app.notify(refusal(e), 'error'))}
    />
  )
}
