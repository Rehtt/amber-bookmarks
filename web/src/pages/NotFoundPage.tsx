import { Link } from 'react-router'

export default function NotFoundPage() {
  return (
    <div className="py-16 text-center">
      <h1 className="mb-2 text-2xl font-semibold">页面不存在</h1>
      <Link to="/" className="text-blue-700 hover:underline">
        返回书签列表
      </Link>
    </div>
  )
}
