# 宁书 CLI

`ningbook-cli` 支持搜索、读取和编辑笔记与日记，也可下载已同步的媒体附件。默认连接 `https://ningbook.1ning.online`。

## 安装

[在 npm 查看版本](https://www.npmjs.com/package/@ningbook/cli) 或从 [GitHub Releases](https://github.com/yish0000/ningbook-cli/releases) 下载独立程序。支持 Linux（含 WSL）和 Windows x64。使用 npm 安装需要 Node.js 18 或以上。

```bash
npm install -g @ningbook/cli
ningbook-cli --version
ningbook-cli auth login
```

直接下载时，按平台选择 `ningbook-cli-linux-x64` 或 `ningbook-cli-windows-x64.exe`，用同一版本的 `SHA256SUMS` 核对文件。将程序重命名为 `ningbook-cli` 或 `ningbook-cli.exe`，放到 PATH 中的目录。Linux 下还需执行 `chmod +x ningbook-cli`。

在网页「设置 → CLI 授权」中可以调整已有授权。用 `ningbook-cli --help` 查看当前安装版本支持的命令。

## 独立待办

需要服务端 0.20.62 和 CLI 0.1.2 或更高版本。0.1.1 不含 `task` 命令。在浏览器授权或编辑已有权限，按需选择「添加独立待办」「读取独立待办」「完成独立待办」。只勾选添加即可随手记录，无须开放日记或笔记本。

```bash
ningbook-cli auth status --json
ningbook-cli task add "下班取快递" --json
ningbook-cli task add "联系供应商" --date 2026-12-19 --json
ningbook-cli task add "联系供应商" --date 2031-05-03 --time 19:10 --advance 10 --timezone Asia/Shanghai --json
ningbook-cli task add "有空整理旧文件" --no-date --json
ningbook-cli task list --today --json
ningbook-cli task complete "$task_id" --json
```

省略日期按运行 CLI 的设备当地日期添加。`--date` 和 `--no-date` 互斥。文字最长 2000 个字符。写入成功表示云端已确认，手机完成同步后才可见。未安排事项不计入首页数字。

从 CLI 0.1.3 和后端 0.20.66 起，`--time HH:MM` 明确请求一次日历提醒，不能与 `--no-date` 同用。`--advance` 指定提前 0 到 1440 分钟，默认 0。`--timezone` 默认 `device`，按接收手机当地时间执行，也可传 IANA 时区。例中日程为上海时间 19:10，19:00 提醒。指定时区且省略日期时，在该时区取今天。

从 CLI 0.1.4 和后端 0.20.67 起，可以给已排期的独立待办设置、修改或取消定时提醒。需要 Web 的「修改或取消独立待办提醒」授权。使用 `task list --json` 读取目标的 id 和 version（需要读取权限）。版本冲突时重新核对，不能盲目重试。设置或取消后等待手机同步，不代表系统日历已写入。

```bash
ningbook-cli task reminder "$task_id" --if-version "$version" --time 15:00 --advance 10 --timezone Asia/Shanghai --json
# 取消时使用最新版本
ningbook-cli task reminder "$task_id" --if-version "$latest_version" --cancel --json
```

手机需要支持指定时刻的客户端（日历内测第 4 版起）、有效登录和日历权限。即使关闭自动提醒也会处理明确请求。单条取消、手动改时刻和清除提醒不会被重复拉取覆盖。多部已授权设备可能分别提醒。旧客户端可能按默认时间处理。`pending_device_sync` 只表示云端已保存请求，无法确认各手机执行结果。后台调度可能延迟，错过的时刻不补发。

`task list` 返回全部未完成的独立待办，自动翻页。`--today` 只返回逾期和今天办理的事项，分别标记为 `overdue` 与 `today`。文章中的复选框不在此授权范围内。

添加和完成都支持 `--request-id UUID`。结果未知时用同一授权及原参数、原请求 ID 重试。默认今天的请求跨午夜重试会返回首次成功写入的日期。

## 从源码构建

使用 Go 1.26 或更新版本，在 [CLI 仓库](https://github.com/yish0000/ningbook-cli) 根目录（包含 `go.mod`）执行以下命令。

```bash
mkdir -p release
go test ./...
go build -o release/ningbook-cli .
./release/ningbook-cli --version
```

Windows 构建时使用 `go build -o release/ningbook-cli.exe .`，在 PowerShell 用 `.\release\ningbook-cli.exe --version` 验证。可将二进制安装到 PATH 中的用户目录，下面示例使用命令名。

### 本地验证 npm 包

在同一目录用 Bash 执行以下命令。`npm pack` 会自动编译两个平台的程序、汇总第三方许可，并将压缩包写入 `release/`。

```bash
mkdir -p release
npm pack
version=$(node -p "require('./package.json').version")
check=$(mktemp -d)
npm install --prefix "$check" "./release/ningbook-cli-$version.tgz"
"$check/node_modules/.bin/ningbook-cli" --version
```

正式发布由 [GitHub Actions](https://github.com/yish0000/ningbook-cli/actions/workflows/release.yml) 在推送 `vX.Y.Z` 标签时执行。标签版本须与 `package.json` 和 `main.go` 一致。

## 授权与查询

```bash
ningbook-cli auth login
ningbook-cli auth status
ningbook-cli notebook list --json
ningbook-cli folder list --notebook '<笔记本ID>' --json
ningbook-cli note list --parent '<笔记本或目录ID>' --json
ningbook-cli note search '会议纪要' --notebook '<笔记本ID>' --json
ningbook-cli note search '会议纪要' --with-text --limit 10 --json
ningbook-cli note get '<笔记ID>'
ningbook-cli note get '<笔记ID>' --format markdown
ningbook-cli note get '<笔记ID>' --media-dir ./attachments --json
ningbook-cli diary list --date 2026-12-11 --with-text
ningbook-cli diary list --from 2026-12-01 --to 2026-12-11 --with-text --json
ningbook-cli diary search '旅行' --from 2026-12-01 --json
ningbook-cli diary list --date 2026-12-11 --format markdown --json
ningbook-cli diary get '<日记ID>' --media-dir ./attachments
```

登录时在浏览器输入终端显示的短码，选择笔记本，或勾选「允许读取日记」开放当前账号的日记。使用 `--media-dir` 还需在授权页勾选「允许下载附件」。已有授权可以在「已授权的客户端」中调整。

- 搜索按字面子串匹配标题或正文，优先显示标题完全匹配、标题开头匹配和标题内匹配，再显示仅正文命中的记录。JSON 的 `snippet` 是命中片段，`matched_in` 标明片段来自正文或标题。日期筛选按日记填写的日期匹配，范围包含首尾日期，可只填一端。
- 笔记和日记的列表及搜索默认返回摘要，加 `--with-text` 批量返回纯文本正文。达到单页正文大小上限时，按响应里的 `next_after` 继续拉取。
- `get`、`list` 和 `search` 都支持 `--format markdown`。列表和搜索会直接带上完整 Markdown，JSON 字段为 `markdown`。Markdown 保留标题、列表、待办、表格和链接，合并单元格按网格展开。白板输出文字标签。图片和音频通过 `nb-media:<媒体ID>` 引用，可用 JSON 附件清单中的 ID 对应本地文件。
- `note get` 和 `diary get` 默认读取纯文本。指定 `--media-dir` 会下载当前记录引用的已同步媒体，校验大小和 SHA-256，同名文件只有校验一致时才会复用。JSON 结果的 `media` 数组包含原始名称和本地路径。普通输出将正文写入 stdout，文件路径写入 stderr。

可以从任意能访问宁书的浏览器确认授权。默认凭据存在系统钥匙串。WSL、SSH 或 CI 环境没有可用钥匙串时，可显式选择文件凭据存储，例如：

```bash
ningbook-cli --profile agent auth login --no-browser --credential-store file
ningbook-cli --profile agent note search '会议纪要' --limit 20 --json
```

文件凭据位于 Go 用户配置目录的 `ningbook-cli/profile-<名称>/`。Linux 通常为 `~/.config`，macOS 为 `~/Library/Application Support`，Windows 为 `%AppData%`。POSIX 文件和目录限制为当前用户访问。Windows 使用用户配置目录继承的文件权限。在测试其他宁书站点时，给新配置的登录命令加 `--server <HTTPS来源>`。本地开发支持 HTTP 回环地址。站点和存储类型在授权后与该配置绑定。

`auth logout` 清除当前配置的本地凭证。如果要立即使已签发的令牌失效，请在网页「设置 → CLI 授权」撤销授权。CLI 自动处理令牌续期。服务器撤销授权、授权到期或刷新结果丢失时，需要重新登录。

## 写入笔记和日记

在网页 CLI 授权页勾选需要的记录类型和写入动作。对已有浏览器或 SSH 公钥授权，打开「设置 → CLI 授权 → 已授权的客户端」，找到对应客户端，点击「编辑权限」，勾选所需操作后点击「保存权限」。原终端无需重新登录或登记公钥。修改会影响共用这项授权的所有终端。

```bash
ningbook-cli note create --parent '<笔记本或目录ID>' --title '会议纪要' --format markdown --file minutes.md --json
ningbook-cli note modify '<笔记ID>' --mode append --file follow-up.txt --json
ningbook-cli note get '<笔记ID>' --format markdown --json
ningbook-cli note modify '<笔记ID>' --mode replace --if-version 3 --format markdown --file revised.md --json
ningbook-cli diary create --date 2026-12-11 --time 18:00 --timezone Asia/Shanghai --title '今日总结' < diary.txt
ningbook-cli diary modify '<日记ID>' --mode append < diary-addendum.txt
```

- 正文从 UTF-8 文件或标准输入读取，默认为纯文本。Markdown 支持标题、列表、待办、表格、链接和代码块。编辑 Markdown 时，保留当前记录的 `nb-media:<媒体ID>` 引用即可保留相应附件。
- `append` 追加到提交时的最新正文。提交前根据原文做过判断时，可以加 `--if-version`。`replace` 替换整篇正文，必须填写刚读取的 `version`。版本冲突时重新读取，再决定如何修改。
- 无人值守任务可预先生成 `--request-id`，网络中断或超时时用相同 UUID 和原始参数重试。CLI 也会自动生成请求 ID，回执中的 `request_id` 或错误中的 `write_request_id` 可用于重试。同一份写入回执在授权范围内可以重复取得。

### 段落级替换

```bash
ningbook-cli note get '<笔记ID>' --format blocks --json
ningbook-cli note modify '<笔记ID>' --mode replace --block 3 --if-version 12 --file paragraph.txt --json
```

`get --format blocks` 返回同一版本的 `version` 和 `blocks`。每个块包含 `index`、`type` 和 `markdown`。块从 1 开始编号，标题、普通段落、整组列表和整张表格各占一个顶层块。`replace --block` 可用纯文本或 Markdown 替换选中的块，输入可以生成一个或多个块。版本冲突时重新读取并定位。日记使用同样的参数。

## SSH 公钥授权

为无人值守任务生成独立的 Ed25519 密钥，在网页「设置 → CLI 授权 → 添加 SSH 公钥」粘贴 `.pub` 文件内容，选择读取范围、需要的写入动作和授权期限。登记后从授权列表复制授权 ID。

```bash
ssh-keygen -t ed25519 -f ~/.ssh/ningbook-agent
ssh-add ~/.ssh/ningbook-agent
ningbook-cli --profile automation auth ssh --grant-id '<授权ID>' --key ~/.ssh/ningbook-agent.pub
ningbook-cli --profile automation note search '会议纪要' --json
```

`--key` 传公钥路径时使用 `ssh-agent` 里的对应私钥。专用任务环境也可以传受当前用户权限保护的未加密私钥文件路径，CLI 在本机完成签名。私钥保存在本地，服务端登记的是公钥。SSH 配置默认在私有文件中缓存短时访问令牌，到期后自动签名换证，无需刷新令牌。网页撤销后，已发出的令牌也会失效。

## Agent 调用

Codex 技能源文件在 [skills/ningbook-cli/](https://github.com/yish0000/ningbook-cli/tree/main/skills/ningbook-cli)。将整个 `ningbook-cli` 技能目录复制到 `${CODEX_HOME:-$HOME/.codex}/skills/` 后，可在下一轮对话中使用，例如「用 `$ningbook-cli` 回顾我上周的宁书日记」。

- `--json` 将成功结果写入 stdout，错误以 `{"error":{"code":"...","message":"..."}}` 写入 stderr。授权提示使用 stderr，日常读取命令可直接在无 TTY 环境运行。
- 列表与搜索每次返回一页，默认 50 条，最多 100 条。用上次 JSON 中的 `next_after` 作为下一次 `--after`，并保留相同筛选条件。读正文使用搜索结果的 `id`。
- 退出码 `0` 为成功，`2` 为参数错误，`3` 为需要授权，`4` 为资源不可访问，`1` 为其他故障，`130` 为手动中断。
- 用 `ningbook-cli doctor` 检查站点能力与凭据存储，用子命令的 `--help` 查看参数。
