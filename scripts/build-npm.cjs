const {execFileSync} = require('node:child_process');
const {mkdirSync, readFileSync, readdirSync, writeFileSync} = require('node:fs');
const {join} = require('node:path');
const {version} = require('../package.json');

const root = join(__dirname, '..');
const dist = join(root, 'release');
const targets = [
  {goos: 'linux', filename: 'ningbook-cli'},
  {goos: 'windows', filename: 'ningbook-cli.exe'},
];

function go(args, env = process.env) {
  return execFileSync('go', args, {cwd: root, env, encoding: 'utf8', stdio: ['ignore', 'pipe', 'inherit']});
}

const licenses = new Map([['Go standard library', go(['env', 'GOROOT']).trim()]]);
mkdirSync(dist, {recursive: true});
for (const {goos, filename} of targets) {
  const env = {...process.env, CGO_ENABLED: '0', GOOS: goos, GOARCH: 'amd64'};
  go(['build', '-mod=readonly', '-trimpath', '-ldflags', `-s -w -X main.version=${version}`,
    '-o', join(dist, filename), '.'], env);

  const modules = go(['list', '-mod=readonly', '-deps', '-f',
    '{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Dir}}{{end}}{{end}}', '.'], env);
  for (const line of modules.split(/\r?\n/).filter(Boolean)) {
    const [name, directory] = line.split('\t');
    licenses.set(name, directory);
  }
}

const notices = [];
for (const [name, directory] of [...licenses.entries()].sort()) {
  const files = readdirSync(directory).filter(file => /^(license|copying|notice)(\.|$)/i.test(file)).sort();
  if (files.length === 0) throw new Error(`Missing license text for ${name}`);
  for (const file of files) {
    notices.push(`${name} (${file})\n\n${readFileSync(join(directory, file), 'utf8').trim()}`);
  }
}
writeFileSync(join(dist, 'THIRD_PARTY_NOTICES.txt'), notices.join('\n\n---\n\n') + '\n');
