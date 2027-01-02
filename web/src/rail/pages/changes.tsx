import { t } from '@/lang'
import { Changes } from '../operator'
import { Column, Page, usePageHost } from './kit'

/** What the user and their leads changed in the settings of this computer, the newest first; the last one can be undone. */
export function ChangesPage() {
  return (
    <Page id="changes">
      <Column><Changes host={usePageHost()} empty={t('What you or a lead changes in the settings shows here')} /></Column>
    </Page>
  )
}
