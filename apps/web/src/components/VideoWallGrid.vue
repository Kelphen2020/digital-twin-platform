<script setup lang="ts">
import type { Camera } from '../types'
import CameraVideo from './CameraVideo.vue'

defineProps<{
  /** Grid cells; null renders an empty slot. */
  cameras: (Camera | null)[]
  layout: number
  big?: boolean
}>()
</script>

<template>
  <div class="wall-grid" :class="[`wall-grid-${layout}`, { 'wall-grid-big': big }]">
    <div v-for="(camera, index) in cameras" :key="camera?.id ?? `empty-${index}`" class="wall-cell">
      <CameraVideo v-if="camera" :camera="camera" />
      <div v-else class="wall-empty">
        <span>空位</span>
      </div>
    </div>
  </div>
</template>
