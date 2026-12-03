import { useState } from 'react'
import { input } from '../lib/ui'

const PRESETS = [
  { value: 1440, label: '1 天' },
  { value: 10080, label: '7 天' },
  { value: 43200, label: '30 天' },
]

const isPreset = (v: number | null) => v === null || v === 0 || PRESETS.some((p) => p.value === v)

interface Props {
  /** null 继承全局，0 关闭，其他为分钟数。自定义输入为空时是 NaN，由提交时校验。 */
  value: number | null
  onChange: (value: number | null) => void
  id?: string
  /** 书签可以继承全局；全局设置本身没有上一级，不提供“继承全局”。 */
  allowInherit?: boolean
  min?: number
  max?: number
}

export default function IntervalSelect({ value, onChange, id, allowInherit = true, min = 60, max = 525600 }: Props) {
  // 选了“自定义”之后，即使输入的数字恰好等于某个预设，也保持自定义状态。
  const [custom, setCustom] = useState(!isPreset(value))
  const selected = custom ? 'custom' : value === null ? 'inherit' : String(value)

  const onSelect = (v: string) => {
    if (v === 'custom') {
      setCustom(true)
      onChange(value !== null && value > 0 ? value : 1440)
      return
    }
    setCustom(false)
    onChange(v === 'inherit' ? null : Number(v))
  }

  return (
    <div className="flex items-center gap-2">
      <select id={id} className={input} value={selected} onChange={(e) => onSelect(e.target.value)}>
        {allowInherit && <option value="inherit">继承全局</option>}
        <option value="0">关闭</option>
        {PRESETS.map((p) => (
          <option key={p.value} value={p.value}>
            {p.label}
          </option>
        ))}
        <option value="custom">自定义</option>
      </select>
      {custom && (
        <>
          <input
            type="number"
            className={`${input} w-32`}
            min={min}
            max={max}
            step={1}
            aria-label="自定义间隔（分钟）"
            value={value === null || Number.isNaN(value) ? '' : value}
            onChange={(e) => onChange(e.target.value === '' ? Number.NaN : Number(e.target.value))}
          />
          <span className="whitespace-nowrap text-sm text-slate-500">分钟</span>
        </>
      )}
    </div>
  )
}
