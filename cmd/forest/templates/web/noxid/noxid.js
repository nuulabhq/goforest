import { execFileSync } from 'node:child_process'
import { isAbsolute, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const cwd = fileURLToPath(new URL('.', import.meta.url))

export function compile(command = 'vite') {
  const { NOXID_BIN: bin, NOXID_DIR: dir } = process.env
  const args = [command, 'src/App.nox']
  if (command === 'vite') args.push('--out-dir', '.noxid')
  if ((bin && !isAbsolute(bin)) || (!bin && dir && !isAbsolute(dir))) {
    throw new Error('Use an absolute path for NOXID_BIN or NOXID_DIR.')
  }
  const cargo = !bin && dir
  if (cargo) args.unshift('run', '--locked', '-q', '--manifest-path', join(dir, 'Cargo.toml'), '-p', 'noxid-cli', '--')
  try {
    execFileSync(cargo ? 'cargo' : bin || 'noxid', args, { cwd, stdio: 'inherit' })
  } catch (error) {
    if (error.code === 'ENOENT') {
      throw new Error('Install noxid on PATH, set NOXID_BIN to its executable or use NOXID_DIR with Cargo and a trusted Noxid checkout.')
    }
    throw error
  }
}

if (process.argv[2] === 'check') compile('check')
