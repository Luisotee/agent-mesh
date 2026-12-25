import { Folder } from 'lucide-react'
import type { ReactNode } from 'react'
import { go } from '../router'
import { useLists, useOlderRuns, type HostLists } from '../use'
import type { Project } from '../lists'
import { Blank, Btn, Column, Page, RowsSkeleton } from './kit'
import { t } from '@/lang'

export interface Of { at: HostLists; project: Project }

/** A page of one project, which its address names; without it, what to do about that. */
export function ProjectPage({ id, sub, actions, children }: { id: string; sub?: string; actions?: (of: Of) => ReactNode; children: (of: Of) => ReactNode }) {
  const lists = useLists()
  const at = lists.find((h) => sub?.startsWith(`${h.host.info.id}:`))
  const project = at?.lists.projects.find((p) => p.key === sub)
  const of = at && project ? { at, project } : undefined
  const older = useOlderRuns(at, !!at?.up && !project)
  return (
    <Page id={id} note={project?.name} actions={of && actions?.(of)}>
      {of ? children(of)
        : older || (at?.loading ?? lists.some((h) => h.loading)) ? <Column><RowsSkeleton /></Column>
        : <Blank icon={Folder} action={<Btn onClick={() => go({ at: 'all' })}>{t('See the projects')}</Btn>}>{t('This project isn’t there any more, or its computer was removed')}</Blank>}
    </Page>
  )
}
