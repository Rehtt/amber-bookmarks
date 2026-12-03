import { useId, useState } from 'react'
import { useTags } from '../api/hooks'
import { input } from '../lib/ui'

interface Props {
  value: string[]
  onChange: (tags: string[]) => void
  id?: string
}

/** 回车或逗号确认一个标签，退格删除最后一个。候选来自已有标签。 */
export default function TagInput({ value, onChange, id }: Props) {
  const [text, setText] = useState('')
  const listId = useId()
  const { data: existing } = useTags()

  const add = (raw: string) => {
    const name = raw.trim()
    if (!name) return
    // 标签不区分大小写，重复的忽略。
    if (!value.some((t) => t.toLowerCase() === name.toLowerCase())) onChange([...value, name])
    setText('')
  }

  const onKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    // 输入法组字过程中的回车是在确认候选词，不是确认标签。
    if (e.nativeEvent.isComposing) return
    if (e.key === 'Enter' || e.key === ',' || e.key === '，') {
      e.preventDefault()
      add(text)
    } else if (e.key === 'Backspace' && text === '' && value.length > 0) {
      onChange(value.slice(0, -1))
    }
  }

  return (
    <div>
      <div className="mb-2 flex flex-wrap gap-1.5">
        {value.map((t) => (
          <span key={t} className="inline-flex items-center gap-1 rounded-full bg-blue-50 px-2.5 py-0.5 text-sm text-blue-800">
            {t}
            <button
              type="button"
              aria-label={`移除标签 ${t}`}
              className="text-blue-500 hover:text-blue-800"
              onClick={() => onChange(value.filter((x) => x !== t))}
            >
              ×
            </button>
          </span>
        ))}
      </div>
      <input
        id={id}
        className={input}
        value={text}
        list={listId}
        placeholder="输入后按回车添加标签"
        onChange={(e) => setText(e.target.value)}
        onKeyDown={onKeyDown}
        onBlur={() => add(text)}
      />
      <datalist id={listId}>
        {existing?.map((t) => <option key={t.id} value={t.name} />)}
      </datalist>
    </div>
  )
}
