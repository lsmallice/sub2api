import { computed, onMounted, reactive } from 'vue'

import {
  KEY_ROTATION_REQUIRED_EVENT,
  keyRotationGateAPI,
  type KeyRotationGateStatus,
} from '@/api/keyRotationGate'

/**
 * Shared key-rotation gate state.
 *
 * Several pages (redeem, recharge, crypto deposit) must show the same
 * remediation card. The state lives at module scope so a single status read
 * serves every page in the session, and the HTTP client's global
 * `key-rotation-required` event keeps it accurate even when a page only finds
 * out through a 403.
 */
export interface KeyRotationGateState {
  /** True once a status read (successful or not) has completed. */
  checked: boolean
  loading: boolean
  /** True while redeem / recharge / crypto deposit must stay blocked. */
  required: boolean
  status: KeyRotationGateStatus | null
}

const state = reactive<KeyRotationGateState>({
  checked: false,
  loading: false,
  required: false,
  status: null,
})

let inflight: Promise<KeyRotationGateStatus | null> | null = null
let listenerBound = false
let sessionVersion = 0
let denialVersion = 0

function bindBlockedEvent(): void {
  if (listenerBound || typeof window === 'undefined') return
  listenerBound = true
  window.addEventListener(KEY_ROTATION_REQUIRED_EVENT, markKeyRotationRequired)
}

/** Mark the user as blocked without a network round-trip. */
export function markKeyRotationRequired(): void {
  denialVersion++
  state.required = true
}

/** Current gate state (read-only use; specs and diagnostics rely on it). */
export function keyRotationGateState(): Readonly<KeyRotationGateState> {
  return state
}

/**
 * Forget the cached status. Call on logout / account switch so a block never
 * follows a different user in the same browser tab.
 */
export function resetKeyRotationGate(): void {
  sessionVersion++
  denialVersion = 0
  state.checked = false
  state.loading = false
  state.required = false
  state.status = null
  inflight = null
}

/**
 * A forced refresh must start after any pending read, so acknowledging a risk
 * never reuses a response evaluated before the acknowledgement. Return null
 * on failure while retaining the previous decision.
 */
export async function ensureKeyRotationGate(force = false): Promise<KeyRotationGateStatus | null> {
  if (typeof window === 'undefined') return null
  if (!force && state.checked) return state.status
  const session = sessionVersion
  if (inflight) {
    if (!force) return inflight
    await inflight
    if (session !== sessionVersion) return null
    return ensureKeyRotationGate(true)
  }
  const startedDenialVersion = denialVersion
  state.loading = true
  const request = (async () => {
    try {
      const status = await keyRotationGateAPI.getStatus()
      if (session !== sessionVersion) return null
      // A newer denied API request wins over this older status read. A fresh
      // authoritative read can still lift the restriction after remediation.
      const effectiveStatus = {
        ...status,
        required: Boolean(status.required || startedDenialVersion !== denialVersion),
      }
      state.status = effectiveStatus
      state.required = effectiveStatus.required
      return effectiveStatus
    } catch {
      // Keep the previous decision; the blocked-request event will correct it.
      return null
    }
  })()
  inflight = request
  try {
    return await request
  } finally {
    if (session === sessionVersion && inflight === request) {
      state.checked = true
      state.loading = false
      inflight = null
    }
  }
}

/**
 * Page-level helper: binds the global blocked event and refreshes the status on
 * mount. Mounting is exactly when the user navigates to a gated page, so the
 * refresh picks up a remediation performed on the API keys page.
 */
export function useKeyRotationGate() {
  bindBlockedEvent()
  onMounted(() => {
    void ensureKeyRotationGate(true)
  })
  return {
    gateState: state,
    required: computed(() => state.required),
    status: computed(() => state.status),
    refresh: () => ensureKeyRotationGate(true),
  }
}
