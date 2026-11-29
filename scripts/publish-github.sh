#!/usr/bin/env bash
# 一键把本模块推到你的 GitHub，并触发 Action 打包，最后把产物下载到 dist/。
#
# 需要：已装 gh（GitHub CLI），以及一个有 repo + workflow 权限的 token。
#
# 用法：
#   export GITHUB_TOKEN=github_pat_xxx
#   ./scripts/publish-github.sh                     # 默认建 private 仓库 hotspot-panel-magisk
#   ./scripts/publish-github.sh my-repo public      # 自定义仓库名与可见性

set -euo pipefail

: "${GITHUB_TOKEN:?先 export GITHUB_TOKEN=你的 token（需要 Contents 与 Workflows 读写权限）}"

REPO_NAME=${1:-hotspot-panel-magisk}
VISIBILITY=${2:-private}
BRANCH=main

if [[ "$VISIBILITY" != "private" && "$VISIBILITY" != "public" ]]; then
    echo "可见性只能是 private 或 public"
    exit 1
fi

command -v gh >/dev/null || { echo "没装 gh，先装 GitHub CLI：https://cli.github.com"; exit 1; }
export GH_TOKEN="$GITHUB_TOKEN"

# 0. 不是 git 仓库就先初始化
if ! git rev-parse --git-dir >/dev/null 2>&1; then
    git init -q
    git branch -M "$BRANCH"
fi

LOGIN=$(gh api user --jq .login)
echo "账号：$LOGIN，仓库：$LOGIN/$REPO_NAME（$VISIBILITY）"

# 1. 建仓库（已存在就复用）并首次推送
if gh repo view "$LOGIN/$REPO_NAME" >/dev/null 2>&1; then
    echo "仓库已存在，直接推送"
    if ! git remote get-url origin >/dev/null 2>&1; then
        git remote add origin "https://github.com/$LOGIN/$REPO_NAME.git"
    fi
    git add -A
    git commit -qm "update: $(date '+%Y-%m-%d %H:%M')" || echo "没有新改动"
    git -c "http.https://github.com/.extraheader=Authorization: Bearer $GITHUB_TOKEN" \
        push -u origin "$BRANCH"
else
    git add -A
    git commit -qm "hotspot panel magisk module" 2>/dev/null || echo "没有改动可提交"
    gh repo create "$LOGIN/$REPO_NAME" --"$VISIBILITY" --source=. --remote=origin --push
fi

# 2. 确保 workflow 文件真的进了仓库（缺 workflow 权限时会被 GitHub 拒绝）
if ! gh api "repos/$LOGIN/$REPO_NAME/contents/.github/workflows/ci.yml?ref=$BRANCH" --jq .name >/dev/null 2>&1; then
    echo "警告：仓库里没有 .github/workflows/ci.yml，检查 token 是否有 Workflows 读写权限"
fi

# 3. 触发打包
echo "触发 workflow ..."
gh workflow run ci.yml --ref "$BRANCH"
sleep 8

RUN_ID=$(gh run list --workflow=ci.yml --branch "$BRANCH" --limit 1 --json databaseId --jq '.[0].databaseId')
if [[ -z "$RUN_ID" || "$RUN_ID" == "null" ]]; then
    echo "没找到运行记录，去网页 Actions 页看一下：https://github.com/$LOGIN/$REPO_NAME/actions"
    exit 1
fi
echo "运行地址：https://github.com/$LOGIN/$REPO_NAME/actions/runs/$RUN_ID"

# 4. 等它跑完（失败的 job 不会让整轮红，android-smoke 是 continue-on-error）
gh run watch "$RUN_ID" || true
gh run view "$RUN_ID" --json conclusion,status --jq '"状态: \(.status)  结论: \(.conclusion)"'

# 5. 把编译产物与截图式诊断拉下来
mkdir -p dist
gh run download "$RUN_ID" -n hotspotd-bin -D dist 2>/dev/null && echo "产物已下载到 dist/" && ls -lh dist || \
    echo "没有 hotspotd-bin 产物，可能构建 job 失败，先看上面的日志"

echo
echo "完成。仓库：https://github.com/$LOGIN/$REPO_NAME"
