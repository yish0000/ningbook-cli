#!/usr/bin/env node
const {spawnSync} = require('node:child_process');
const {constants} = require('node:os');
const {join} = require('node:path');
const {os, cpu} = require('../package.json');

if (!os.includes(process.platform) || !cpu.includes(process.arch)) {
  console.error(`ningbook-cli: unsupported platform ${process.platform}/${process.arch}`);
  process.exit(1);
}

const filename = process.platform === 'win32' ? 'ningbook-cli.exe' : 'ningbook-cli';
const binary = join(__dirname, '..', 'release', filename);
const result = spawnSync(binary, process.argv.slice(2), {stdio: 'inherit', windowsHide: true});

if (result.error) {
  console.error(`ningbook-cli: could not start the bundled executable (${result.error.code})`);
}
process.exitCode = result.status ?? (result.signal ? 128 + constants.signals[result.signal] : 1);
