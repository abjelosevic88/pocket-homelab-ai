import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { useApp } from '../../lib/app-context'
import { api, V1 } from '../../lib/api'
import { Select } from '../../components/Select'
import { accountName, accountNote } from '../../components/AgentPicker'
import { Loading } from '../../components/ui'
import { Section, useSaveSettings } from './common'
import { AppAPIKeySection } from './AppAPIKey'

interface ModelCatalog {
  models: { id: string; name: string; description?: string }[]
  model_efforts: Record<string, string[]>
  default_effort: string
  default_model: string
  default_name: string
  claude_default_model: string
  claude_default_name: string
}

export function AppDefaultsTab() {
  const { settings, accounts } = useApp()
  const save = useSaveSettings()
  const [catalog, setCatalog] = useState<ModelCatalog | null>(null)
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const [revision, setRevision] = useState(0)
  useEffect(() => {
    let active = true
    setLoading(true); setError(''); setCatalog(null)
    api.get<ModelCatalog>(`${V1}/settings/app-models`)
      .then(data => { if (active) setCatalog(data) })
      .catch(e => { if (active) setError((e as Error).message) })
      .finally(() => { if (active) setLoading(false) })
    return () => { active = false }
  }, [settings?.claude.account_id, settings?.app_account_id, settings?.claude.model, revision])
  if (!settings) return <Loading />
  const value = settings.app_model || ''
  const models = catalog?.models || []
  const missing = !!value && !!catalog && !models.some(m => m.id === value)
  const options = [
    { value: '', label: `Follow Claude default${catalog ? ` · ${catalog.claude_default_name}` : ''}` },
    ...models.map(m => ({ value: m.id, label: m.name, description: m.description })),
    ...(value && !models.some(m => m.id === value) ? [{ value, label: `${value}${missing ? ' (unavailable)' : ' (saved)'}` }] : []),
  ]
  const effectiveModel = value || catalog?.claude_default_model || ''
  const efforts = catalog?.model_efforts[effectiveModel] || []
  const effort = settings.app_effort || ''
  const effortNames: Record<string, string> = { low: 'Low', medium: 'Medium', high: 'High', xhigh: 'Extra high', max: 'Max' }
  const automatic = efforts.includes('medium') ? 'Medium' : 'Model default'
  const unsupported = !!effort && !!catalog && !efforts.includes(effort)
  const effortOptions = [
    { value: '', label: `Automatic · ${automatic}` },
    ...efforts.map(level => ({ value: level, label: effortNames[level] || level })),
    ...(effort && !efforts.includes(effort) ? [{ value: effort, label: `${effortNames[effort] || effort} (${catalog ? 'unavailable for this model' : 'saved'})` }] : []),
  ]
  const claudeAccounts = accounts.filter(a => a.provider === 'claude')
  const acctName = (id: number) => { const a = claudeAccounts.find(x => x.id === id); return a ? accountName(a, claudeAccounts) : 'Unavailable account' }
  const appAccount = settings.app_account_id ?? -1
  const accountOptions = [
    { value: '-1', label: `Follow chat default · ${acctName(settings.claude.account_id || 0)}` },
    ...claudeAccounts.map(a => ({
      value: String(a.id), label: a.label, keywords: a.email,
      description: accountNote(a),
    })),
    ...(appAccount >= 0 && !claudeAccounts.some(a => a.id === appAccount) ? [{ value: String(appAccount), label: 'Unavailable account' }] : []),
  ]
  const current = value ? models.find(m => m.id === value)?.name || value : catalog?.claude_default_name
  return (
    <div className="stack loose">
      <AppAPIKeySection />
      <Section title="Connected apps" sub="Your default for text generation in Travel, Money, Day, and Bookshelf.">
        <div className="stack">
          <div className="field">
            <span className="label">Account for apps</span>
            <Select label="Account for apps" value={String(appAccount)} options={accountOptions} disabled={saving} onChange={async id => {
              setSaving(true)
              try { await save({ app_account_id: Number(id) }, 'App account saved') } finally { setSaving(false) }
            }} />
            <span className="help">The Claude subscription connected apps use: text generation, and conversations they start (e.g. Projects) unless the app picks a login itself. Separate from the one your chats use.</span>
          </div>
          <div className="field">
            <span className="label">Default model for apps</span>
            <Select label="Default model for apps" value={value} options={options} disabled={loading || saving} onChange={async model => {
              setSaving(true)
              try {
                const supported = catalog?.model_efforts[model || catalog.claude_default_model] || []
                await save({ app_model: model, app_effort: !effort || supported.includes(effort) ? effort : '' }, 'App default saved')
              } finally { setSaving(false) }
            }} />
            <span className="help">Changes save automatically and apply to your next request in any app set to “Use Pocket AI default”. A model selected in an individual app takes precedence.</span>
          </div>
          <div className="field">
            <span className="label">Effort level for apps</span>
            <Select label="Effort level for apps" value={effort} options={effortOptions} disabled={loading || saving || !catalog || !efforts.length} onChange={async level => {
              setSaving(true)
              try { await save({ app_effort: level }, 'App effort saved') } finally { setSaving(false) }
            }} />
            <span className="help">Higher effort allows more reasoning and may take longer. Automatic uses Medium when supported, otherwise the model’s own default.</span>
            {!loading && catalog && !efforts.length && <span className="help">This model does not offer an effort setting.</span>}
            {unsupported && <span className="help" role="status">Your saved effort is not supported by this model; Automatic applies.</span>}
            <span className="help">Applies across connected apps, including apps with their own model choice. Unsupported levels use Automatic. Changing the default model resets an unsupported effort to Automatic.</span>
          </div>
          {loading && <p className="muted small" role="status">Loading models from your Claude account…</p>}
          {saving && <p className="muted small" role="status">Saving…</p>}
          {missing && <p className="muted small" role="status">Your saved model is no longer offered by this account. Choose another model or follow the Claude default.</p>}
          {error && <div className="row wrap"><span className="muted small" role="status">{error}</span><button type="button" className="btn sm" onClick={() => setRevision(v => v + 1)}>Retry models</button></div>}
          {!loading && !error && current && <p className="muted small" role="status">Current app default: <strong>{current}</strong>.</p>}
          <p className="muted small">Logins are added under <Link to="/settings/machines">Machines</Link>. “Follow Claude default” follows the model there; when no specific model is selected, connected apps use Sonnet.</p>
        </div>
      </Section>
      <Section title="Panels" sub="Models Pocket AI itself uses for your panels.">
        <div className="field">
          <span className="label">Reads a plan’s phases</span>
          <Select label="Model that reads a plan’s phases" value={settings.phases_model || ''} disabled={loading || saving}
            options={[
              { value: '', label: 'Sonnet (default)', description: 'Quick and good at lists; reads even long plans well' },
              ...models.filter(m => m.id !== 'sonnet').map(m => ({ value: m.id, label: m.name, description: m.description })),
              ...(settings.phases_model && !models.some(m => m.id === settings.phases_model) ? [{ value: settings.phases_model, label: `${settings.phases_model} (saved)` }] : []),
            ]}
            onChange={async model => {
              setSaving(true)
              try { await save({ phases_model: model }, 'Saved: the next reading of a plan’s phases uses it') } finally { setSaving(false) }
            }} />
          <span className="help">The model that reads the phases out of a Refine panel’s plan (the Phases tab), and again for each new version. It runs on the account for apps above. Phases already read stay as they are until the plan changes or you read them again.</span>
        </div>
        {(() => {
          const levels = catalog?.model_efforts[settings.phases_model || 'sonnet'] || []
          const cur = settings.phases_effort || ''
          return <div className="field">
            <span className="label">Its effort level</span>
            <Select label="Effort level for reading a plan’s phases" value={cur} disabled={loading || saving || !catalog || !levels.length}
              options={[
                { value: '', label: 'Medium (default)' },
                ...levels.filter(l => l !== 'medium').map(l => ({ value: l, label: effortNames[l] || l })),
                ...(cur && !levels.includes(cur) ? [{ value: cur, label: `${effortNames[cur] || cur} (${catalog ? 'not offered by this model' : 'saved'})` }] : []),
              ]}
              onChange={async level => {
                setSaving(true)
                try { await save({ phases_effort: level }, 'Saved: the next reading of a plan’s phases uses it') } finally { setSaving(false) }
              }} />
            <span className="help">{levels.length ? 'Medium is plenty for reading a list out of a plan; higher levels take longer and use more of your plan’s limit.' : catalog ? 'This model has no effort levels.' : ''}</span>
          </div>
        })()}
      </Section>
      <Section title="Your model preferences" sub="These settings belong to your account.">
        <p className="muted small">Set defaults for new Claude and Codex chats under <Link to="/settings/agents">Agents</Link>. App defaults control text generation requested by connected apps. Existing chats keep their own model.</p>
      </Section>
    </div>
  )
}
