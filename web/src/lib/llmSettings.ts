import type { Settings, SettingsPatch } from '../api/types'

const SETTING_LABELS: Record<string, string> = {
  auto_summarize: '自动摘要',
  llm_max_input_chars: '最大输入字符数',
}

/** 把服务端返回的损坏设置键翻译成界面文字，未知的键原样显示。 */
export function invalidSettingLabels(keys: string[] | undefined): string {
  return (keys ?? []).map((k) => SETTING_LABELS[k] ?? k).join('、')
}

/** 设置页“摘要与 LLM”表单的值。apiKey 是新输入的 key，空表示不改；clearKey 表示清除已保存的 key。 */
export interface LLMForm {
  autoSummarize: boolean
  baseURL: string
  model: string
  apiKey: string
  clearKey: boolean
  maxInputChars: string
  language: string
  prompt: string
}

export function llmFormFrom(s: Settings): LLMForm {
  return {
    autoSummarize: s.auto_summarize,
    baseURL: s.llm_base_url,
    model: s.llm_model,
    apiKey: '',
    clearKey: false,
    maxInputChars: String(s.llm_max_input_chars),
    language: s.summary_language,
    prompt: s.summary_prompt,
  }
}

/** 只包含和已保存值不同的字段。没有改动时返回空对象。 */
export function llmPatch(s: Settings, f: LLMForm): SettingsPatch {
  const p: SettingsPatch = {}
  // 库里的值已损坏时，表单显示的是默认值；即使和默认值一样也要提交，用来覆盖损坏的值。
  const bad = (key: string) => s.invalid_llm_settings?.includes(key) === true
  if (f.autoSummarize !== s.auto_summarize || bad('auto_summarize')) p.auto_summarize = f.autoSummarize
  if (f.baseURL.trim() !== s.llm_base_url) p.llm_base_url = f.baseURL.trim()
  if (f.model.trim() !== s.llm_model) p.llm_model = f.model.trim()
  if (!s.api_key_from_env) {
    if (f.apiKey.trim()) p.llm_api_key = f.apiKey.trim()
    else if (f.clearKey && s.has_api_key) p.llm_api_key = ''
  }
  const n = Number(f.maxInputChars)
  if (f.maxInputChars.trim() !== '' && (n !== s.llm_max_input_chars || bad('llm_max_input_chars'))) {
    p.llm_max_input_chars = n
  }
  if (f.language.trim() !== s.summary_language) p.summary_language = f.language.trim()
  if (f.prompt.trim() !== s.summary_prompt) p.summary_prompt = f.prompt.trim()
  return p
}

/** 提交前的本地校验，范围与服务端一致。返回错误文字或 null。 */
export function llmFormError(s: Settings, f: LLMForm): string | null {
  const n = Number(f.maxInputChars)
  if (f.maxInputChars.trim() === '' || !Number.isInteger(n) || n < s.min_llm_max_input_chars || n > s.max_llm_max_input_chars) {
    return `最大输入字符数必须是 ${s.min_llm_max_input_chars} 到 ${s.max_llm_max_input_chars} 之间的整数`
  }
  if ([...f.prompt.trim()].length > 2000) return '提示词不能超过 2000 个字符'
  if (!f.language.trim()) return '摘要语言不能为空'
  return null
}

/** 测试连接的请求体：只带表单里有内容的字段，缺省的用已保存值。 */
export function llmTestBody(s: Settings, f: LLMForm): { llm_base_url?: string; llm_model?: string; llm_api_key?: string } {
  const b: { llm_base_url?: string; llm_model?: string; llm_api_key?: string } = {}
  if (f.baseURL.trim()) b.llm_base_url = f.baseURL.trim()
  if (f.model.trim()) b.llm_model = f.model.trim()
  if (!s.api_key_from_env && f.apiKey.trim()) b.llm_api_key = f.apiKey.trim()
  return b
}
