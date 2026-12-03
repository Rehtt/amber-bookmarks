// 共享的 Tailwind 类名，避免每个页面重复写一长串。

export const input =
  'w-full rounded-md border border-slate-300 bg-white px-3 py-2 text-sm shadow-sm ' +
  'focus:border-blue-500 focus:outline-none focus:ring-1 focus:ring-blue-500 disabled:bg-slate-100'

const btn =
  'inline-flex items-center justify-center rounded-md px-3 py-2 text-sm font-medium ' +
  'focus:outline-none focus:ring-2 focus:ring-blue-500 focus:ring-offset-1 disabled:cursor-not-allowed disabled:opacity-50'

export const btnPrimary = `${btn} bg-blue-600 text-white hover:bg-blue-700`
export const btnSecondary = `${btn} border border-slate-300 bg-white text-slate-700 hover:bg-slate-50`
export const btnDanger = `${btn} border border-red-300 bg-white text-red-700 hover:bg-red-50`

export const label = 'mb-1 block text-sm font-medium text-slate-700'
export const card = 'rounded-lg border border-slate-200 bg-white p-4 shadow-sm'
