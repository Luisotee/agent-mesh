import { mkdtempSync, rmSync } from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import type { TestProject } from 'vitest/node'
import { buildBinaries } from './harness'

/** Builds meshd, mesh-term, mesh, mesh-relay and the fakes once for the whole run (each file used to build its own: six `go build`s times 13 files). */
export default function setup(project: TestProject): () => void {
  const dir = mkdtempSync(path.join(os.tmpdir(), 'amd-bins-'))
  const remove = () => rmSync(dir, { recursive: true, force: true })
  try {
    buildBinaries(dir)
  } catch (e) {
    remove() // vitest runs no teardown for a setup that threw
    throw e
  }
  project.provide('bins', dir)
  return remove
}
