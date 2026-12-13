import type { Metadata } from 'next'
import { Chat } from '@/components/chat/Chat'
import { PageHeader } from '@/components/shell/PageHeader'

export const metadata: Metadata = { title: 'Ask SAGE' }

export default function ChatPage() {
  return (
    <>
      <PageHeader title="Ask SAGE" description="Ask about your cluster in plain English and get an answer from what is running right now." />
      <Chat />
    </>
  )
}
