import { describe, expect, it } from 'vitest'
import type { Settings } from '../api/types'
import { invalidSettingLabels, llmFormError, llmFormFrom, llmPatch, llmTestBody } from './llmSettings'

const base: Settings = {
  snapshot_interval_minutes: 10080,
  min_interval_minutes: 60,
  max_interval_minutes: 525600,
  browser_auto_download: false,
  proxy_url: '',
  auto_summarize: false,
  llm_base_url: 'https://llm.example/v1',
  llm_model: 'm1',
  llm_max_input_chars: 16000,
  summary_language: '简体中文',
  summary_prompt: '',
  default_summary_prompt: 'default',
  has_api_key: true,
  api_key_last4: 'abcd',
  api_key_from_env: false,
  llm_configured: true,
  min_llm_max_input_chars: 1000,
  max_llm_max_input_chars: 200000,
}

describe('llmPatch', () => {
  it('没有改动时为空对象', () => {
    expect(llmPatch(base, llmFormFrom(base))).toEqual({})
  })
  it('只包含改动的字段并去掉首尾空白', () => {
    const f = { ...llmFormFrom(base), model: ' m2 ', autoSummarize: true, maxInputChars: '20000' }
    expect(llmPatch(base, f)).toEqual({ llm_model: 'm2', auto_summarize: true, llm_max_input_chars: 20000 })
  })
  it('key 留空不提交，输入了才提交，清除提交空字符串', () => {
    expect(llmPatch(base, llmFormFrom(base))).not.toHaveProperty('llm_api_key')
    expect(llmPatch(base, { ...llmFormFrom(base), apiKey: ' k ' }).llm_api_key).toBe('k')
    expect(llmPatch(base, { ...llmFormFrom(base), clearKey: true }).llm_api_key).toBe('')
    expect(llmPatch({ ...base, has_api_key: false }, { ...llmFormFrom(base), clearKey: true })).not.toHaveProperty('llm_api_key')
  })
  it('环境变量提供 key 时从不提交 key', () => {
    const s = { ...base, api_key_from_env: true }
    const f = { ...llmFormFrom(s), apiKey: 'x', clearKey: true }
    expect(llmPatch(s, f)).not.toHaveProperty('llm_api_key')
    expect(llmTestBody(s, f)).not.toHaveProperty('llm_api_key')
  })
  it('提示词清空可以恢复默认', () => {
    const s = { ...base, summary_prompt: 'custom' }
    expect(llmPatch(s, { ...llmFormFrom(s), prompt: '  ' }).summary_prompt).toBe('')
  })
})

describe('损坏的设置', () => {
  const bad: Settings = { ...base, invalid_llm_settings: ['auto_summarize', 'llm_max_input_chars'] }
  it('即使表单值等于默认值也提交，用来覆盖', () => {
    expect(llmPatch(bad, llmFormFrom(bad))).toEqual({ auto_summarize: false, llm_max_input_chars: 16000 })
  })
  it('保存后用返回的设置重置表单，没有待提交的改动', () => {
    const saved: Settings = { ...bad, invalid_llm_settings: undefined, llm_model: 'm2', has_api_key: true, api_key_last4: 'wxyz' }
    expect(llmPatch(saved, llmFormFrom(saved))).toEqual({})
    expect(llmFormFrom(saved).apiKey).toBe('')
  })
})

describe('invalidSettingLabels', () => {
  it('翻译已知的键，未知的原样显示', () => {
    expect(invalidSettingLabels(['auto_summarize', 'llm_max_input_chars'])).toBe('自动摘要、最大输入字符数')
    expect(invalidSettingLabels(['something_new'])).toBe('something_new')
    expect(invalidSettingLabels(undefined)).toBe('')
  })
})

describe('llmFormError', () => {
  it('校验范围', () => {
    const f = llmFormFrom(base)
    expect(llmFormError(base, f)).toBeNull()
    expect(llmFormError(base, { ...f, maxInputChars: '999' })).toMatch(/最大输入/)
    expect(llmFormError(base, { ...f, maxInputChars: '1.5' })).toMatch(/最大输入/)
    expect(llmFormError(base, { ...f, maxInputChars: '' })).toMatch(/最大输入/)
    expect(llmFormError(base, { ...f, prompt: '字'.repeat(2001) })).toMatch(/提示词/)
    expect(llmFormError(base, { ...f, language: ' ' })).toMatch(/语言/)
  })
})

describe('llmTestBody', () => {
  it('只带有内容的字段', () => {
    expect(llmTestBody(base, { ...llmFormFrom(base), baseURL: '', apiKey: 'k' })).toEqual({ llm_model: 'm1', llm_api_key: 'k' })
  })
})
