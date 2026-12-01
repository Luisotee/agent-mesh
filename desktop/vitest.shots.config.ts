import { defineConfig } from 'vitest/config'

// The README pictures (`pnpm shots`): the built app driven over CDP against a real meshd, like the e2e tests, but
// not one of them: it writes files under docs/media and is not part of `pnpm e2e` or the gate.
export default defineConfig({
  test: {
    environment: 'node',
    include: ['e2e/**/*.shots.ts'],
    testTimeout: 180_000,
    hookTimeout: 180_000,
    fileParallelism: false,
  },
})
