import { AppWindow } from 'lucide-react'
import { useApp } from '@/context'
import { install, useInstallOffer } from '@/web/install'
import { Btn, Row } from './kit'
import { t } from '@/lang'

/** Putting this page among the apps, where the browser can: a button, or on an iPhone the way there. */
export function InstallRow() {
  const app = useApp()
  const offer = useInstallOffer()
  if (!offer) return null
  return <Row icon={AppWindow} name={offer === 'ios' ? t('Add to the Home Screen') : t('Install as an app')} lines={[offer === 'ios' ? t('In Safari tap Share, then Add to Home Screen. It opens without the browser’s bars, and only then can it notify you.') : t('It opens in a window of its own')]} actions={offer !== 'ios' && <Btn onClick={() => void install().catch(() => app.notify(t('The browser did not install it'), 'error'))}>{t('Install')}</Btn>} />
}
