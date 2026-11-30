import { describe, expect, it } from 'vitest'
import { modelVendor, vendorOf, vendorOfKind, vendorOfModel, type Vendor } from './vendor'

describe('vendors', () => {
  it('knows a CLI by its kind', () => {
    expect(['claude', 'agy', 'opencode', 'copilot', 'codex', 'Claude ', 'mystery'].map(vendorOfKind)).toEqual(['claude', 'gemini', 'opencode', 'copilot', 'openai', 'claude', 'other'])
  })

  it('knows a model by its name or family', () => {
    const cases: Record<string, Vendor> = {
      'claude-sonnet-5-5': 'claude', opus: 'claude', haiku: 'claude', 'anthropic/claude-opus-5-5': 'claude',
      'gemini-4-neon-high': 'gemini', neon: 'gemini', 'gemini-3-pro': 'gemini', hydrogen: 'gemini', carbon: 'gemini', argon: 'gemini',
      'gpt-5': 'openai', 'gpt-5-pro': 'openai', 'o3-pro': 'openai', 'openai/gpt-5-pro': 'openai', 'o3-mini': 'openai', 'openai/gpt-5': 'openai', codex: 'openai', 'gpt-oss-120b-medium': 'openai',
      'deepseek-v4': 'deepseek', 'deepseek-v4-flash': 'deepseek', 'deepseek-v4-pro': 'deepseek', '': 'other', 'llama-4': 'other',
      // An effort word (`flash`, `pro`) is not a vendor: these were Gemini marks before.
      flash: 'other', pro: 'other',
      // Every provider `opencode models` lists under `opencode/` and `opencode-go/`, plus agy's own.
      'opencode/beam-free': 'other', 'opencode/big-pickle': 'other', 'opencode/deepseek-v4.1-flash-free': 'deepseek',
      'opencode/flint-40b-free': 'other', 'opencode/hy4-flash-free': 'tencent', 'opencode/iceman-free': 'other',
      'opencode/mimo-v2.6-flash-free': 'xiaomi', 'opencode/nemotron-3.5-lightning-free': 'nvidia', 'opencode/nemotron-3.5-super-vl-free': 'nvidia',
      'opencode/seaglass-alpha-free': 'other', 'opencode/tidepool-alpha-free': 'other',
      'opencode-go/beam-free': 'other', 'opencode-go/claude-haiku-5-5': 'claude', 'opencode-go/deepseek-v4-pro': 'deepseek',
      'opencode-go/deepseek-v4.1-flash': 'deepseek', 'opencode-go/gemini-4-argon': 'gemini', 'opencode-go/glm-5.3': 'zai',
      'opencode-go/glm-5.3-flash': 'zai', 'opencode-go/gpt-5.6-luna': 'openai', 'opencode-go/gpt-6-luna': 'openai',
      'opencode-go/grok-4.7': 'xai', 'opencode-go/hungerg-free': 'other', 'opencode-go/hy3': 'tencent', 'opencode-go/hy4': 'tencent',
      'opencode-go/hy4-flash-free': 'tencent', 'opencode-go/hy4-preview': 'tencent', 'opencode-go/iceman-contributor-free': 'other',
      'opencode-go/kimi-k2.7-code': 'moonshot', 'opencode-go/kimi-k3': 'moonshot', 'opencode-go/kimi-k3.1-pro': 'moonshot',
      'opencode-go/longcat-2.5': 'meituan', 'opencode-go/mimo-v2.6-flash': 'xiaomi', 'opencode-go/mimo-v2.6-pro': 'xiaomi',
      'opencode-go/minimax-m3': 'minimax', 'opencode-go/minimax-m3.1-flash': 'minimax',
      'opencode-go/muse-spark-1.2-contributor': 'other', 'opencode-go/muse-spark-1.3-contributor': 'other',
      'opencode-go/qwen3.7-plus': 'qwen', 'opencode-go/qwen3.8-flash': 'qwen', 'opencode-go/qwen3.8-max': 'qwen', 'opencode-go/qwen4-max': 'qwen',
      'opencode-go/step-5-preview': 'stepfun',
    }
    for (const [m, v] of Object.entries(cases)) expect(vendorOfModel(m), m).toBe(v)
  })

  it('draws an agent in the plan its usage is billed to, whichever model runs on it', () => {
    // The CLI's plan, today.
    expect(vendorOf('opencode', 'deepseek-v4')).toBe('opencode')
    expect(vendorOf('opencode', 'kimi-k3.1-pro')).toBe('opencode')
    expect(vendorOf('opencode', '')).toBe('opencode')
    expect(vendorOf('copilot', 'claude-sonnet-5-5')).toBe('copilot')
    expect(vendorOf('agy', 'claude-opus-5-5-low')).toBe('gemini')
    expect(vendorOf('agy', 'gpt-oss-120b-medium')).toBe('gemini')
    expect(vendorOf('codex', 'gemini-4')).toBe('openai')
    expect(vendorOf('claude', 'sonnet')).toBe('claude')
    expect(vendorOf('claude', 'claude-opus-5-5')).toBe('claude')
    expect(vendorOf('claude', '')).toBe('claude')
    // The Claude-via-Go hook: a Claude agent on another provider's known model bills OpenCode.
    expect(vendorOf('claude', 'gpt-5')).toBe('opencode')
    expect(vendorOf('claude', 'glm-5.3')).toBe('opencode')
    expect(vendorOf('claude', 'kimi-k3.1-pro')).toBe('opencode')
    // A model id the app does not know could still be a Claude one: keep the CLI's plan.
    expect(vendorOf('claude', 'mystery')).toBe('claude')
    expect(vendorOf('unknown-cli', 'gemini-4')).toBe('other')
    expect(vendorOf('unknown-cli', '')).toBe('other')
  })

  it('draws a model shown on its own in its provider\'s mark, falling back to the CLI\'s', () => {
    expect(modelVendor('opencode', 'deepseek-v4')).toBe('deepseek')
    expect(modelVendor('copilot', 'claude-sonnet-5-5')).toBe('claude')
    expect(modelVendor('opencode', '')).toBe('opencode')
    expect(modelVendor('claude', 'gpt-5')).toBe('openai')
    expect(modelVendor('claude', 'glm-5.3')).toBe('zai')
    expect(modelVendor('claude', 'kimi-k3.1-pro')).toBe('moonshot')
    expect(modelVendor('agy', 'sonnet')).toBe('claude')
    expect(modelVendor('codex', 'gemini-4')).toBe('gemini')
    expect(modelVendor('unknown-cli', 'mystery')).toBe('other')
  })
})
