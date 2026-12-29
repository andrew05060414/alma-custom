# 这个分支改了什么

上游是 [yetone/alma](https://github.com/yetone/alma)（MIT）。这里只多一件事：看板页的数据来自 Multica。

| 文件 | 作用 |
| --- | --- |
| `server-go/internal/multicaboard/` | 把 Alma 的看板接口翻成 `multica` 命令，新加 |
| `server-go/cmd/multica-board/` | 小样：不动已装的 Alma，在旁边开一个带 Multica 看板的入口，新加 |
| `server-go/internal/server/multicaboard.go` | 整包版的开关 `ALMA_MULTICA_BOARD=1`，新加 |
| `server-go/internal/server/g162_boardgo.go` | 上游文件，只改 4 行：开关打开时用上面的看板 |

## 跑小样

```
cd server-go
go run ./cmd/multica-board -multica <multica 命令路径> -web https://<Multica 地址>/<工作区> -default "<小队名>"
```

打开 http://127.0.0.1:23101 ，进看板页。加 `-readonly` 就只能看。关掉程序就还原。

## 看板动作对应什么

| 在看板上 | Multica 里 |
| --- | --- |
| 新卡片（标题可写 `@名字`） | 建票，停在 backlog，不开工 |
| 拖到进行中 / Start | 改 in_progress，派给 `@名字`；没人接就给 `-default` |
| 拖回待办 | 停掉正在跑的，票退回 backlog |
| Send back with a note | 留评论，原来的人接着干 |
| Accept / 拖到完成 | done |
| Delete | 停掉正在跑的，票改成 cancelled |

## 跟上游

`upstream` 分支是上游 main 的原样镜像，改动都在 `multica-board`。提交信息带 `[skip ci]`，不跑上游那几条发布和 macOS 测试流程。

```
git fetch https://github.com/yetone/alma main && git push origin FETCH_HEAD:refs/heads/upstream
git merge FETCH_HEAD
cd server-go && go test ./internal/multicaboard ./cmd/multica-board
```

会撞的只有 `g162_boardgo.go` 那 4 行，和 `docs/board.md` 里的接口约定。
