/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { create } from 'zustand'

// Ping latency is a pure network-connect measurement, kept separate from the
// persisted model test (response_time/test_time) above it conceptually. It is
// never written to the channel record: each call re-measures from scratch, so
// this store only needs to live for the current session.

export type PingStatus = 'idle' | 'pinging' | 'success' | 'error'

export interface PingResult {
  status: PingStatus
  latencyMs?: number
  error?: string
}

const IDLE_RESULT: PingResult = { status: 'idle' }

interface PingStoreState {
  results: Record<number, PingResult>
  setResult: (id: number, result: PingResult) => void
}

export const usePingStore = create<PingStoreState>((set) => ({
  results: {},
  setResult: (id, result) =>
    set((state) => ({ results: { ...state.results, [id]: result } })),
}))

/** Subscribes to one channel's ping result only, so unrelated pings do not re-render this card/row. */
export function usePingResult(id: number): PingResult {
  return usePingStore((state) => state.results[id] ?? IDLE_RESULT)
}
