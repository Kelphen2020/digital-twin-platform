import { reactive } from 'vue'
import { fetchWatermarkSettings } from '../api'
import type { WatermarkSettings } from '../types'

/** Shared watermark state: settings (server side), current capture trace code. */
export const watermarkState = reactive<{
  settings: WatermarkSettings
  loaded: boolean
  trace: string
  traceText: string
}>({
  settings: { enabled: true, text: '{tenant} · {user} · {time} · {trace}' },
  loaded: false,
  trace: '',
  traceText: '',
})

export async function loadWatermark(): Promise<void> {
  try {
    const resp = await fetchWatermarkSettings()
    if (resp.item) watermarkState.settings = resp.item
  } catch {
    // keep built-in defaults so the watermark still works when the API fails
  } finally {
    watermarkState.loaded = true
  }
}
