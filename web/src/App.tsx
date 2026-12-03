import { Route, Routes } from 'react-router'
import Layout from './components/Layout'
import RequireAuth from './components/RequireAuth'
import { LoginPage, SetupPage } from './pages/AuthPages'
import BookmarkDetailPage from './pages/BookmarkDetailPage'
import BookmarkListPage from './pages/BookmarkListPage'
import JobsPage from './pages/JobsPage'
import NotFoundPage from './pages/NotFoundPage'
import SettingsPage from './pages/SettingsPage'
import SnapshotViewer from './pages/SnapshotViewer'
import TagsPage from './pages/TagsPage'

export default function App() {
  return (
    <Routes>
      <Route path="/login" element={<LoginPage />} />
      <Route path="/setup" element={<SetupPage />} />
      <Route element={<RequireAuth />}>
        <Route element={<Layout />}>
          <Route index element={<BookmarkListPage />} />
          <Route path="bookmarks/:id" element={<BookmarkDetailPage />} />
          <Route path="bookmarks/:id/snapshots/:sid" element={<SnapshotViewer />} />
          <Route path="tags" element={<TagsPage />} />
          <Route path="jobs" element={<JobsPage />} />
          <Route path="settings" element={<SettingsPage />} />
          <Route path="*" element={<NotFoundPage />} />
        </Route>
      </Route>
    </Routes>
  )
}
