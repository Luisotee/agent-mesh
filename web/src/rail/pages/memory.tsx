import { Cpu, Lock, Play, TriangleAlert } from 'lucide-react'
import { useCallback, useEffect, useState } from 'react'
import { meta } from '@/actions'
import { MemoryAnswer as A, MemoryChoice, MemoryClass as C, MemoryPromptKind, type GetLocalMemoryResponse, type MemoryHolder, type SetLocalMemoryRequest } from '@/gen/agentmesh/v1/mesh_pb'
import type { HostRuntime } from '@/model'
import { Btn, Group, Pick, Row, Section, useAct, useReadOnly } from './kit'
import { en, t, tr } from '@/lang'

type Say = SetLocalMemoryRequest['set']
const WORD: Record<number, string> = { [A.ASK]: en('Ask first'), [A.ALWAYS]: en('Always close'), [A.NEVER]: en('Never close') }

const used = (h: MemoryHolder) =>
  [h.returnedMib > 0n ? t('gives back {mib} MB of graphics memory', { mib: String(h.returnedMib) }) : h.gpuMib > 0n && t('{mib} MB of graphics memory', { mib: String(h.gpuMib) }), h.ramMib > 0n && t('{mib} MB of memory', { mib: String(h.ramMib) })].filter(Boolean).join(', ')

/** What holds memory on a computer, what may be closed for a local model, and the question up now. */
export function LocalMemory({ host }: { host: HostRuntime }) {
  const [memory, setMemory] = useState<GetLocalMemoryResponse>()
  const readOnly = useReadOnly(host)
  const { busy, act } = useAct()
  // A device that may only look is not told what runs on the computer.
  const load = useCallback(() => (readOnly ? Promise.resolve() : host.client.getLocalMemory({}).then(setMemory, () => setMemory(undefined))), [host.client, readOnly])
  useEffect(() => {
    void load()
    const every = setInterval(() => void load(), 5000)
    return () => clearInterval(every)
  }, [load])
  if (!memory || (memory.holders.length === 0 && !memory.prompt && memory.gamesKept.length === 0 && !memory.offForGame)) return null

  const set = (say: Say) => act(() => host.client.setLocalMemory({ meta: meta(), set: say }).then(load))
  const button = (label: string, say: Say) => <Btn disabled={busy} onClick={() => set(say)}>{label}</Btn>
  const p = memory.prompt
  const choose = (label: string, choice: MemoryChoice) => button(label, { case: 'choice', value: { $typeName: 'agentmesh.v1.MemoryPromptChoice', promptId: p!.id, choice } })
  const rank = (h: MemoryHolder) => h.class * 2 + (h.answer === A.ALWAYS ? 0 : 1)
  const holders = memory.holders.filter((h) => h.class !== C.SYSTEM).sort((a, b) => rank(a) - rank(b) || Number(b.gpuMib + b.ramMib - a.gpuMib - a.ramMib))
  const system = memory.holders.filter((h) => h.class === C.SYSTEM).map((h) => h.name)
  return (
    <Section name={t('Make room for local models')}>
      <Group>
        {p?.kind === MemoryPromptKind.GAME && (
          <Row icon={TriangleAlert} name={t('A game started')} lines={[t('{model} is turned off in 1 minute to free the graphics card.', { model: p.model })]} actions={<>{choose(t('Keep it running'), MemoryChoice.KEEP)}{button(t('Never stop for {game}', { game: p.game }), { case: 'keepGame', value: p.game })}</>} />
        )}
        {p?.kind === MemoryPromptKind.ROOM && (
          <Row icon={TriangleAlert} name={t('{model} needs {mib} MB more', { model: p.model, mib: String(p.shortMib) })} actions={<>{choose(t('Close {name}', { name: p.holderName }), MemoryChoice.CLOSE)}{choose(t('Move it now'), MemoryChoice.MOVE)}{choose(t('Wait for it'), MemoryChoice.WAIT)}</>} />
        )}
        {memory.offForGame && (
          <Row icon={Play} name={t('The local models are off for {game}', { game: memory.offForGame })} lines={[t('They can start again 5 minutes after it closes')]} actions={button(t('Never stop for {game}', { game: memory.offForGame }), { case: 'keepGame', value: memory.offForGame })} />
        )}
        {!memory.appHere && <Row icon={Lock} name={t("Only agent-mesh's own things are freed until the desktop app runs on that computer.")} />}
        {holders.map((h) => (
          <Row
            key={h.key}
            icon={Cpu}
            name={h.name}
            lines={[used(h), h.class === C.OWN && t('agent-mesh frees this by itself'), h.class === C.PERSON && t('Only you can turn this off: {where}', { where: h.where }), h.closed && t('Closed to make room; it comes back when the model stops')]}
            actions={h.class === C.PROGRAM && (
              <>
                {h.closed && button(t('Turn it back on'), { case: 'reopen', value: h.key })}
                <Pick label={h.name} value={tr(WORD[h.answer] ?? WORD[A.ASK]!)} disabled={busy} entries={[A.ASK, A.ALWAYS, A.NEVER].map((answer) => ({ label: tr(WORD[answer]!), onSelect: () => set({ case: 'answer', value: { $typeName: 'agentmesh.v1.MemoryProgramAnswer', key: h.key, answer } }) }))} />
              </>
            )}
          />
        ))}
        {system.length > 0 && <Row icon={Lock} name={t('Never touched')} lines={[system.join(', ')]} />}
        {memory.gamesKept.map((game) => (
          <Row key={game} icon={Play} name={game} lines={[t('The model keeps running during this game')]} actions={button(t('Forget'), { case: 'forgetGame', value: game })} />
        ))}
      </Group>
    </Section>
  )
}
