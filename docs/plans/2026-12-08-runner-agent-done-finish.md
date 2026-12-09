---
id: 2026-12-08-runner-agent-done-finish
title: "Runner: kết thúc bước khi agent đã nộp kết quả cuối, không để dev server nền làm treo LOOP"
status: active
parent_issue: issue-1796315744909848892
plan_run: run-1796717608926609172
supersedes:
---
# Runner: kết thúc bước khi agent đã nộp kết quả cuối, không để dev server nền làm treo LOOP

> Plan cũ (run `run-1796316046764320689`) không lưu được `fix-plan.md` ra ngoài workspace. Bản này viết lại toàn bộ dựa trên code `origin/main@a2a5620` (2026-12-08). D1, D2, D6, D7 đã merge; không tạo lại issue cho chúng.

> **Cập nhật 2026-12-09 (sau khi đồng bộ upstream v0.4.5+, PR #35):** upstream đã mở rộng `SOPDrainDeadline` (`internal/runtime/codebuddy_background_stream.go`) từ chỉ CodeBuddy sang **mọi** CLI. 2,5s (`ConversationTerminalResultDrain`) sau sự kiện `result` cuối, nếu CLI vẫn sống thì runner tự dừng nó và báo task theo kết quả protocol (`Success`, exit 0). Tín hiệu này dùng cùng kênh `Completed()` với detector của plan. Grace của detector tối thiểu 10s, nên detector không bao giờ phát trước, và gắn vào là code chết. Đã kiểm chứng: CLI cursor giả in `result` rồi giữ `setsid sleep 3600` → task `Success` sau 2,5s, `sleep` bị dọn. **Quyết định (2026-12-09, owner uỷ quyền cho session điều phối): chọn phương án A.** Giữ drain của upstream làm cơ chế dừng. Bỏ việc gắn detector (D4/D5) và xoá detector cùng các phần chỉ phục vụ nó (`agent_done.go`, `LastActivityTime` của D2, `Config.AgentDoneGracePeriod` của D7; cờ `-agent-done-grace` giữ lại dạng no-op, có cảnh báo deprecated). Giữ `domain.ParseGateResult` (D3), vì engine dùng. Vẫn làm: dọn con cháu trước khi gửi tín hiệu pgid và chờ có giới hạn, D10, D8 (viết lại theo drain), D9. Tài liệu vận hành: `docs/runner-agent-done.md`.

## Bối cảnh & phân tích

### Hiện tượng (Website Bitgert, runner native `dev-chicken`, `-concurrency 1`)
- D7 implement (Bitgert): agent xong khoảng 19:45 (push, gate pass, `turn_ended success`). `cursor-agent` không thoát vì `pnpm dev:cms` (next dev :3001) chạy nền là con của nó. Chỗ chạy duy nhất của runner bị giữ đến khoảng 23:03.
- D4 review-uiux (Bitgert) bị lặp lại: gate pass ghi lúc 23:05:39, nhưng LoopForge vẫn hiện `running` và gate trống. `cursor-agent` và dev server :3000 vẫn sống.
- Người vận hành không muốn phải dừng process trên máy. Khi cần can thiệp thì dùng tạm dừng (Pause) trên LoopForge.

### Nguyên nhân gốc (xác nhận lại trên code hiện tại)
1. Agent bật dev server nền (`block_until_ms: 0`) và không tắt. Shell nền tự gọi `setsid` nên ra khỏi process group của CLI.
2. `cursor-agent -p` không thoát khi lượt model kết thúc nếu shell nền của nó còn chạy.
3. `internal/runner/exec.go` `executeHostCommand`: goroutine Wait chờ `readDone` x2 (EOF stdout/stderr) rồi mới gọi `cmd.Wait()`, sau đó mới đóng `processDone`. Vòng `select` chỉ trả kết quả khi có `processDone`. `d.running` chỉ giảm trong `defer` của `executeTask` (`internal/runner/daemon.go`).
4. Engine chỉ đọc gate sau khi runner báo task xong (`internal/engine/node_execute.go` → `readGateResultFrom` / `applyGateResult`, `internal/engine/gate_submit.go`). Gate đã nằm ở `.agentflow/gate-results/<nodeID>/attempt-<n>.json` nhưng LoopForge chưa đọc tới.
5. `terminateProcessGroup` chỉ gửi tín hiệu tới `-pgid`. Shell nền đã `setsid` không bị dừng. bwrap có `--unshare-pid` nên khi bwrap bị dừng thì cả namespace bị dừng theo (`internal/runtime/sandbox_process.go`).

### Hiện trạng code sau D1, D2, D6, D7 (origin/main)
- **D1 (đã có):** `ProtocolObserver.Completed()` (`internal/runtime/protocol.go`) trả channel, đóng khi stream có sự kiện kết thúc lượt. Observer nil thì trả nil channel (an toàn trong `select`).
- **D2 (đã có):** `eventBatcher.lastActivity` + `LastActivityTime()` (`internal/runner/exec.go`). Chỉ stdout/stderr được tính là hoạt động; dòng `system` và `observation` không tính.
- **D6 (đã có):** `descendantTracker` (`internal/runner/proctree_linux.go`, bản no-op ở `proctree_other.go`). Theo dõi `/proc` mỗi 250ms khi CLI còn sống, chụp thêm một lần ngay trước `terminate()`, rồi `killAll()` trong `defer` của `executeHostCommand`. Có kiểm tra start time để tránh PID bị tái dùng. Chỉ dùng cho đường host.
- **D7 (đã có):** `Config.AgentDoneGracePeriod` (mặc định 60s, tối thiểu 10s), cờ `-agent-done-grace` và biến môi trường (`cmd/agentflow-runner/main.go`), getter `Daemon.AgentDoneGracePeriod()`. Đã có hai chỗ `TODO(Item-3)` trong `executeHostCommand` và `executeSandboxProcess`, đặt sẵn để gắn detector.
- Đường dẫn gate đúng node/attempt đã có trong `task.Invocation.GateResultPath`, do engine tạo bằng `gateResultPath(nodeControlKey, attempt)`. `prepareInvocationWorkspace` (`internal/runner/outputs.go`) **xoá gate cũ trước khi chạy**, nên gate cũ đã được chặn một lớp. Detector cần thêm lớp thứ hai (xem D3).
- Kiểm tra gate hợp lệ hiện chỉ có trong `internal/engine/gate_submit.go` (`readGateResultFrom`, private). Runner không gọi được. Cần tách ra dùng chung, không chép thêm một bản.

### Phát hiện mới khi đọc lại code (ảnh hưởng thiết kế D4)
- **Đường host có thể kẹt cả khi Pause.** Goroutine Wait chỉ gọi `cmd.Wait()` sau khi cả hai pipe trả EOF. Nếu process con đã `setsid` nhưng vẫn giữ FD stdout/stderr thừa kế, `terminate()` (chỉ dừng pgid) không làm pipe đóng. `processDone` không bao giờ đóng, và `defer` của `executeHostCommand` đợi `<-processDone` **trước** `tracker.killAll()`. Vậy gọi `terminate()` trên đường agent-done thôi là không đủ: phải `killAll()` các process con cháu **trước khi** chờ `processDone`, và chờ có giới hạn thời gian. Thứ tự này cũng sửa luôn đường Cancel/Pause khi có shell nền giữ pipe.
- Đường sandbox (`runtime.runCommand`) đã có `cmd.WaitDelay`, nên không kẹt vì pipe. bwrap bị dừng thì cả PID namespace bị dừng. Với `localSandbox` (driver `local`) không có PID namespace: chỉ `SIGKILL -pgid`, nên process con đã `setsid` vẫn sống (cần D10). Với docker exec cần kiểm chứng xem process trong container có bị dừng khi ctx bị huỷ không (AC của D5).

### Người dùng / mục tiêu
- **Người vận hành LoopForge:** không phải SSH vào dừng process. Thấy rõ khi runner chủ động kết thúc bước.
- **LOOP / engine:** nhận gate ngay khi agent đã nộp kết quả. Node và LOOP sau được chạy.
- **Chỉ số thành công:** thời gian từ lúc gate được ghi đến lúc task runner terminal ≤ grace + 15s, kể cả khi có dev server nền. Không còn trường hợp phải dừng process bằng tay vì lý do này.

### Phạm vi
- **Trong phạm vi:** runner daemon (host + sandbox), dùng chung việc kiểm tra gate, dọn process con cháu cho `localSandbox`, test tự động, lớp phụ A (luật trong prompt), tài liệu.
- **Ngoài phạm vi:** sửa run đang treo của Bitgert (D4, D7), phương án C (preview do runner quản lý), tăng concurrency (D), thực thi local trong control plane (`internal/runtime/runner.go` `ExecutorRunner.Run` đã có `waitForProcessTerminalDrain`; không đổi), merge khi chưa qua review/vote.

### Giả định / câu hỏi mở
- Giả định: tool MCP `submit_gate_result` ghi file gate một lần, gần như nguyên tử. Detector vẫn phải chịu được file đang ghi dở: parse lỗi thì coi như chưa có gate và thử lại ở lần kiểm tra sau.
- Câu hỏi mở (không chặn): 60s có phù hợp không. Sau khi D4 chạy thật, đo khoảng từ `result` đến khi CLI tự thoát ở những bước bình thường, rồi chỉnh mặc định bằng cờ `-agent-done-grace`. Không cần sửa code.

### Mô hình miền
- `RunnerTask` (ID, RunID, NodeID, Attempt, `Invocation.GateResultPath`) → một lần chạy CLI → stream protocol (`result`) → file gate (`domain.GateResult`) → engine `applyGateResult`.
- Runner sở hữu: vòng đời process, lease, slot `d.running`. Engine sở hữu: ý nghĩa của gate và chuyển node. Runner **chỉ kiểm tra gate để quyết định dừng**. Runner không diễn giải quyết định (pass/fail…) và không gửi gate trong `Complete`: gate vẫn đi qua `collectTaskOutputs` như hiện nay.

## Quyết định (ngày, ai duyệt, phương án loại)
- **2026-12-03 ~23:34 (giờ VN), anh (owner) duyệt hướng B:** runner tự kết thúc bước khi agent đã nộp kết quả cuối, thay vì chờ process CLI thoát.
- **A** (luật trong prompt/skill) là lớp phụ (D9). Chỉ giảm số lần phải dọn, không phải bảo đảm.
- **Loại D** (tăng concurrency): chỉ né vấn đề, bước treo vẫn treo, cổng và RAM vẫn bị chiếm.
- **Hoãn C** (preview do runner quản lý): nhiều việc và chưa chặn được các lệnh nền khác. Xem `docs/proposals/frontend-preview-delivery-lifecycle.md`.
- **2026-12-08:** lập lại plan vào `docs/plans/` (run `run-1796717608926609172`). D1, D2, D6, D7 ghi là đã xong.
- Quyết định kỹ thuật trong plan này:
  1. Điều kiện kết thúc phải đủ **cả ba**: `observer.Completed()` đã đóng, có gate **hợp lệ** đúng `Invocation.GateResultPath`, và không có hoạt động stdout/stderr mới trong `AgentDoneGracePeriod`.
  2. Kết quả task khi runner chủ động dừng: `RunnerTaskSuccess`, `exitCode 0`. Engine đọc gate để quyết định. Không dùng mã thoát do bị dừng.
  3. Pause/Cancel luôn thắng. Nếu đã `canceled` thì detector không chạy, và ngược lại không được đổi `canceled` thành success.
  4. Kiểm tra gate dùng chung một hàm ở `internal/domain`. Engine và runner cùng gọi hàm này.

## Architecture note

### Hình dạng đích
Dự án là Go monolith: control plane (`internal/engine`, `internal/httpapi`) và runner daemon (`internal/runner`). Không có UI trong phạm vi này. Mặc định chung "UI-only frontend + backend riêng" không áp dụng ở đây: thay đổi chỉ ở backend (runner), và **contract runner↔control plane (`CompleteRequest`, `RunnerTask`) không đổi**.

```
internal/domain/gate_result.go      ParseGateResult(raw) (*GateResult, error)   ← nguồn duy nhất kiểm tra gate
        ▲                                   ▲
internal/engine/gate_submit.go     internal/runner/agent_done.go
(readGateResultFrom → gọi domain)  agentDoneDetector: Completed() + gate + idle  → chan reason
                                            │
                     ┌──────────────────────┴───────────────────────┐
     executeHostCommand (exec.go)                   executeSandboxProcess (exec.go)
     snapshot → killAll descendants → terminate pgid   cancel execCtx → bwrap/docker/local dừng
     → chờ processDone có giới hạn                       → local: proctree dọn con cháu (D10)
                     └──────────────► agentDoneResult(): Success + log ◄──┘
```

### Ranh giới và độ ổn định
- **Không đổi (ổn định):** API runner↔control plane, cách engine đọc gate qua outputs, đường dẫn gate `.agentflow/gate-results/<node>/attempt-<n>.json`, ngữ nghĩa Pause (`Engine.Pause` → `cancelRunnerTasksForRun` → `DesiredState=cancel`).
- **Mở rộng sau (v2):**
  - Detector để dạng interface nhỏ (`Completed() <-chan struct{}`, `LastActivityTime() time.Time`, hàm đọc gate). Như vậy có thể dùng lại cho conversation runner hoặc cho C (preview do runner quản lý) mà không phải sửa vòng `select`.
  - Có thể thêm lý do kết thúc khác (ví dụ khi đạt giới hạn max-turns) bằng cách thêm giá trị `reason`.
- **Không được tự trói mình:**
  - Không gửi nội dung gate trong `Complete`. Engine vẫn là nơi duy nhất diễn giải gate.
  - Không đưa logic "đã xong" vào provider cụ thể (cursor). Detector chỉ dựa trên `ProtocolObserver` chung.

### Dùng lại
- `ProtocolObserver.Completed()` (D1), `LastActivityTime()` (D2), `descendantTracker` (D6), `AgentDoneGracePeriod` (D7).
- `domain.ParseGateResult` thay cho bản kiểm tra private trong engine (D3).
- `proctree` chuyển sang package dùng chung `internal/proctree` để `runtime.localSandbox` dùng được (D10). Runner import lại. Không chép code.
- `agentDoneResult(...)` là một helper trong `exec.go`, dùng chung cho đường host và đường sandbox (D4 tạo, D5 dùng).

### Tiêu chuẩn clean code
- Detector là struct riêng, test được không cần process thật: inject clock/ticker và hàm đọc gate. Mỗi lần kiểm tra là một hàm thuần `evaluate(now) (done bool, reason string)`.
- Vòng `select` trong `exec.go` chỉ thêm **một** case `<-agentDone`. Logic nằm trong detector và helper, không viết inline.
- Không in secret: log chỉ gồm task ID, node ID, attempt, gate decision, đường dẫn gate tương đối và thời gian chờ. Không in reason/findings của gate, env hay prompt.
- Linux-only tách bằng build tag như `proctree_linux.go` / `proctree_other.go`.

### Chính sách nợ kỹ thuật
- **Cho phép:** grace period cấu hình theo runner, chưa theo node. Đổi khi có node cần preview sống qua bước sau. Lúc đó dùng C hoặc cờ opt-out theo node.
- **Cho phép:** chỉ dùng polling (ticker ~1s) để đọc gate, không dùng inotify. Đổi khi có số đo cho thấy tốn CPU.
- **Cấm:** chép phần kiểm tra gate sang runner. Cấm kết luận task theo mã thoát khi runner chủ động dừng. Cấm sửa ngữ nghĩa Pause.

### Rủi ro → giảm thiểu
| Rủi ro | Giảm thiểu |
|---|---|
| Cắt ngang agent còn làm (ví dụ agent nộp gate rồi vẫn chạy test) | Bắt buộc đủ 3 điều kiện. Thời gian chờ đếm lại mỗi khi có stdout/stderr mới. Tối thiểu 10s (D7). |
| Gate cũ hoặc của node khác kích hoạt nhầm | Chỉ đọc `Invocation.GateResultPath`. Gate đã bị xoá trước khi chạy. Thêm kiểm tra `mtime >= taskStart`. |
| Race giữa Pause và agent-done | Đã `canceled` thì bỏ qua detector. Detector chỉ phát một lần. Có test cho cả hai thứ tự. |
| Đường host kẹt vì pipe bị giữ | `killAll` trước khi chờ `processDone`, có timeout (D4). |
| Preview mà bước sau cần bị tắt | Ghi rõ trong MR và docs. Hướng lâu dài là C. |
| docker exec không dừng process bên trong | D5 kiểm chứng. Nếu không dừng thì ghi nợ và mở issue riêng, không âm thầm bỏ qua. |

## Hạng mục

Thứ tự triển khai (tuần tự, không có đợt song song): **D3 → D4 → D10 → D5 → D8 → D9.** D4, D10 và D5 đều sửa `internal/runner/exec.go` (D10 đổi chỗ gọi `newDescendantTracker` ở `executeHostCommand`), nên **không chạy song song** với nhau. D9 sửa `internal/engine/gate_submit.go` giống D3, nên chạy sau D3 (đã bảo đảm nhờ thứ tự trên).

| Item | Deps (chỉ deps thật, chưa xong) | Lý do |
|---|---|---|
| D3 | — (D1, D2 đã xong) | nền |
| D4 | D3 | dùng detector; D6 đã xong |
| D10 | D4 | cùng file `exec.go` |
| D5 | D4, D10 | dùng `agentDoneResult`, cùng `exec.go`; local sandbox cần D10 |
| D8 | D3, D4, D5, D10 | test hành vi của cả bốn |
| D9 | D4, D5 | tài liệu phản ánh hành vi thật; sau D3 (cùng `gate_submit.go`) |

### D1 — `ProtocolObserver.Completed()` ✅ đã xong
- Đã merge (#3, PR #3). Files: `internal/runtime/protocol.go`. Không tạo lại issue.

### D2 — Activity timestamp trong `eventBatcher` ✅ đã xong
- Đã merge (#4). Files: `internal/runner/exec.go` (`lastActivity`, `LastActivityTime`). Không tạo lại issue.

### D6 — Dọn descendant qua `/proc` + tracker setsid ✅ đã xong
- Đã merge (#5, PR #4). Files: `internal/runner/proctree_linux.go`, `proctree_other.go`, test tương ứng. Không tạo lại issue.

### D7 — `AgentDoneGracePeriod` ✅ đã xong
- Đã merge (#6, vào `main` cùng PR #4). Files: `internal/runner/daemon.go`, `cmd/agentflow-runner/main.go`. Không tạo lại issue.

### D3 — Hàm kiểm tra gate dùng chung + `agentDoneDetector` ✅ đã xong (detector đã xoá sau quyết định A)
- `domain.ParseGateResult` đã merge và engine đang dùng. `agentDoneDetector` (`internal/runner/agent_done.go`) bị xoá ở PR D10/D8/D9, vì drain của upstream đã thay vai trò của nó.
- **Goal:** Có một nơi duy nhất kiểm tra gate hợp lệ, và một detector độc lập, test được, trả tín hiệu khi đủ 3 điều kiện "agent đã xong".
- **Acceptance Criteria:**
  - `domain.ParseGateResult(raw []byte) (*GateResult, error)` có đúng các quy tắc hiện có trong `readGateResultFrom`: chuẩn hoá decision, reason bắt buộc, `human` phải có actionRequired, giới hạn kích thước và findings. `engine.readGateResultFrom` gọi hàm này. Mọi test engine hiện có về gate vẫn pass, không phải sửa kỳ vọng.
  - `agentDoneDetector` trong `internal/runner/agent_done.go` nhận: `completed <-chan struct{}`, `lastActivity func() time.Time`, `readGate func() (*domain.GateResult, time.Time /*mtime*/, error)`, `taskStart time.Time`, `grace time.Duration`, clock/ticker có thể inject. Detector trả `Done() <-chan agentDoneReason`, phát **tối đa một lần**, và có `Stop()`.
  - Unit test (clock giả) phát tín hiệu khi đủ 3 điều kiện. **Không phát** khi:
    - chưa có `Completed`;
    - có `Completed` nhưng không có gate;
    - gate parse lỗi hoặc đang ghi dở;
    - gate có `mtime < taskStart` (gate cũ);
    - có hoạt động mới trong khoảng grace (thời gian chờ đếm lại);
    - `GateResultPath` rỗng (task không có gate, ví dụ terminal hoặc mock), khi đó detector là no-op.
  - Bộ đọc gate thật chỉ đọc `filepath.Join(workspace, Invocation.GateResultPath)` sau khi kiểm tra `domain.SafeWorkspaceRelPath`. Không có fallback sang đường dẫn khác.
  - `go test ./internal/domain/... ./internal/engine/... ./internal/runner/...` pass. `go vet` sạch.
- **Files:** `internal/domain/gate_result.go` (mới), `internal/domain/gate_result_test.go` (mới), `internal/engine/gate_submit.go` (chỉ `readGateResultFrom`), `internal/runner/agent_done.go` (mới), `internal/runner/agent_done_test.go` (mới).
- **Deps:** D1, D2 (đã xong).
- **Size:** M
- **Lane:** shared-foundation / backend (runner)
- **Architecture fit:** Gom việc kiểm tra gate về domain, nguồn duy nhất. Detector là seam thuần, không động tới vòng `select`. Đây là nền cho D4 và D5.
- **Ngoài phạm vi:** Gắn detector vào `exec.go`, dừng process.

### D4 — Gắn detector vào đường host (`executeHostCommand`) + dọn con cháu đúng thứ tự ⛔ superseded bởi drain của upstream
- **Lý do:** `SOPDrainDeadline` của upstream đã dừng CLI 2,5s sau `result` trên đường host, nên detector không bao giờ phát trước. Phần còn giá trị đã làm: mọi đường dừng (Pause/Cancel, stall, drain) giờ chạy `SnapshotNow` → `KillAll` (con cháu đã setsid) → `terminateProcessGroup`, và `defer` chờ `processDone` có giới hạn (`processStopWait = cancelGrace + 5s`). Mã thoát do bị dừng không thành `Failed`, vì `protocolProcessError(…, stoppedAfterDrain)` lấy kết quả protocol.
- **Goal:** Khi chạy host mà agent đã xong nhưng CLI chưa thoát (vì shell hoặc dev server nền), runner dọn hết cây process, báo task `Success` theo gate và trả slot.
- **Acceptance Criteria:**
  - Thay `TODO(Item-3)` trong `executeHostCommand` bằng detector (D3), dùng `batcher.observer.Completed()`, `batcher.LastActivityTime`, `task.Invocation.GateResultPath`, `d.cfg.AgentDoneGracePeriod`. Detector chỉ bật khi `task.Invocation != nil` và `GateResultPath != ""`.
  - Khi nhận tín hiệu (và chưa `canceled`), thứ tự dừng là: `tracker.snapshotNow()` → `tracker.killAll()` (con cháu đã setsid) → `terminateProcessGroup` → chờ `processDone` **có giới hạn** (ví dụ `cancelGrace + 5s`). Hết giờ thì đóng pipe (stdout/stderr reader) để goroutine Wait chạy tiếp, không treo.
  - Áp dụng cùng thứ tự "killAll trước, chờ processDone có giới hạn" cho đường Cancel/Pause, để đường này không kẹt khi pipe bị process nền giữ. Có test riêng.
  - Helper `agentDoneResult(batcher, gate, waited)` trả `execResult{status: Success, exitCode: 0}`, gọi `finalizeProtocol(true)`, ghi observation `lifecycle/agent.done_terminated` (level warn). Log `log.Printf` gồm task, run, node, attempt, decision, grace, thời gian thực chờ. **Không** in reason, findings, env, prompt.
  - Mã thoát do bị dừng (SIGTERM/SIGKILL) **không** được thành `Failed`.
  - Pause thắng: đã `canceled` thì detector bị `Stop()`. Nếu detector đã phát mà sau đó có cancel trước khi trả kết quả thì vẫn trả `Canceled`. Có test cho cả hai thứ tự.
  - Test Linux (`exec_agent_done_host_linux_test.go`): một CLI giả (shell script) in dòng `result` theo protocol, ghi gate hợp lệ đúng path, rồi `setsid sleep 3600 &` giữ stdout. Kiểm tra:
    - task trả `Success` sau ≈ grace (dùng grace test ngắn qua cấu hình hoặc hook);
    - process `sleep` đã chết;
    - `d.running` về 0.
  - Test CLI tự thoát bình thường: kết quả và exit code như cũ, detector không phát.
- **Files:** `internal/runner/exec.go` (chỉ `executeHostCommand` + helper `agentDoneResult`), `internal/runner/exec_agent_done_host_linux_test.go` (mới), có thể sửa `internal/runner/exec_cancel_test.go` (thêm case pipe bị giữ).
- **Deps:** D3 (D1, D2, D6 đã xong).
- **Size:** M
- **Lane:** backend (runner)
- **Architecture fit:** Chỉ thêm một case trong `select`. Dùng lại tracker của D6. `agentDoneResult` dùng chung với D5. Contract với control plane không đổi.
- **Ngoài phạm vi:** Đường sandbox (D5), sửa engine.

### D10 — Chuyển `proctree` thành package dùng chung, dọn con cháu cho `localSandbox` ✅ đã xong
- `internal/proctree` (`Tracker`, `NewTracker`, `Start`, `SnapshotNow`, `KillAll`). Test D6 đã chuyển theo. `runtime.localSandbox.Exec` dùng `descendantReaper` (`internal/runtime/process_descendants.go`). Khi huỷ ctx thì **luôn** dọn cả cây. Khi thoát bình thường thì chỉ dọn nếu lệnh có process group riêng. Điểm lệch so với AC ban đầu: AC chỉ yêu cầu khi `Setpgid`, nhưng lệnh Agent của runner chạy qua driver local không đặt `OwnProcessGroup`, nên chỉ bật theo `Setpgid` sẽ không dọn được cursor-agent. bwrap và docker không đổi. Test: `internal/runtime/sandbox_local_descendants_linux_test.go`.
- **Goal:** `runtime.localSandbox` (driver `local`, không có PID namespace) cũng dọn được process con cháu đã setsid khi bị huỷ, nhờ dùng lại tracker của D6 thay vì chép code.
- **Acceptance Criteria:**
  - Chuyển `descendantTracker` và các hàm `/proc` sang `internal/proctree` (export `Tracker`, `NewTracker`, `Start`, `SnapshotNow`, `KillAll`), giữ build tag linux/other. `internal/runner` dùng package mới. Toàn bộ test D6 chuyển theo và vẫn pass.
  - `runtime.runCommand` (hoặc `localSandbox.Exec`): khi `SysProcAttr.Setpgid` và driver `local`, tạo tracker khi process start, gọi `SnapshotNow` + `KillAll` trước `SIGKILL -pgid` ở cuối hàm. bwrap và docker **không** bật tracker (đã có namespace hoặc supervisor).
  - Test Linux: `localSandbox.Exec` với lệnh tạo `setsid sleep` rồi huỷ ctx. `sleep` phải chết.
  - Không đổi hành vi của `processSandbox` (bwrap/seatbelt) và `dockerSandbox`.
- **Files:** `internal/proctree/` (mới: `tracker_linux.go`, `tracker_other.go`, test), `internal/runner/proctree_linux.go`, `internal/runner/proctree_other.go`, `internal/runner/proctree_*_test.go` (xoá hoặc chuyển), `internal/runner/exec.go` (chỉ đổi chỗ tạo/gọi tracker sang `proctree`), `internal/runtime/process.go`, `internal/runtime/sandbox_local.go`, `internal/runtime/sandbox_local_test.go` (hoặc file test mới `sandbox_local_descendants_linux_test.go`).
- **Deps:** D4 (cùng file `exec.go`; D6 đã xong).
- **Size:** M
- **Lane:** shared-foundation / backend
- **Architecture fit:** Một nguồn duy nhất cho việc dọn cây process, cả runner và runtime cùng dùng.
- **Ngoài phạm vi:** Gắn detector (D5).
- **Thứ tự:** D10 **luôn chạy sau D4** (không song song). D4 chỉ gọi API tracker hiện có (`snapshotNow`, `killAll`), không sửa `proctree_*`. D10 sau đó đổi các chỗ gọi đó trong `exec.go` sang `internal/proctree`.

### D5 — Gắn detector vào đường sandbox (`executeSandboxProcess`) ⛔ superseded bởi drain của upstream
- **Lý do:** đường sandbox đã có `drainDeadline` → `cancel()` execCtx. Đã kiểm chứng: local dọn con cháu nhờ D10 (`TestDrainStopsLocalSandboxProcessAndReapsDevServer`). Có test bwrap (`TestDrainStopsBwrapSandboxProcessAndReapsDevServer`), nhưng test tự skip trên máy không tạo được sandbox bwrap. **Docker:** chưa kiểm chứng trên máy này. Theo code, lệnh Agent thường không có supervisor trong container, nên huỷ ctx chỉ dừng client `docker exec`. Ghi là nợ, cần mở issue riêng. Slot vẫn được trả.
- **Goal:** Khi chạy trong sandbox (bwrap, docker, local) mà agent đã xong, runner dừng sandbox process, dọn luôn shell nền và dev server, rồi báo `Success` theo gate.
- **Acceptance Criteria:**
  - Thay `TODO(Item-3)` trong `executeSandboxProcess` bằng detector (D3), cùng điều kiện bật như D4. Khi detector phát và chưa `canceled` thì gọi `cancel()` execCtx (bwrap bị dừng thì cả PID namespace bị dừng; local thì D10 dọn con cháu). Khi nhận `done`, trả `agentDoneResult(...)` (dùng lại helper của D4) **thay vì** `protocolProcessError`/`exitCode`.
  - Phân biệt được `stoppedByAgentDone` với `stoppedAfterDrain` và `canceled`. Pause/Cancel thắng giống D4.
  - Test với sandbox giả (implement `flowruntime.Sandbox` trong test): `Exec` block đến khi ctx bị huỷ, sink phát `result` và gate được ghi. Kiểm tra task `Success`, `Exec` bị huỷ, slot được trả.
  - Test có bwrap (skip nếu máy không có bwrap): lệnh tạo `setsid sleep &` trong sandbox. Sau khi agent-done, `sleep` không còn trên host.
  - Docker: test hoặc chạy tay kiểm chứng huỷ ctx có dừng process trong container. Không dừng thì ghi nợ trong MR và mở issue riêng, **không** chặn merge D5.
- **Files:** `internal/runner/exec.go` (chỉ `executeSandboxProcess`), `internal/runner/exec_agent_done_sandbox_test.go` (mới), `internal/runner/exec_agent_done_bwrap_linux_test.go` (mới).
- **Deps:** D4 (dùng `agentDoneResult` + cùng file `exec.go`), D10 (cho driver local, cùng `exec.go`). D3 có qua D4; D1, D2 đã xong.
- **Size:** M
- **Lane:** backend (runner)
- **Architecture fit:** Dùng lại detector và helper. Không thêm khái niệm mới vào interface `Sandbox`.
- **Ngoài phạm vi:** Sửa `ExecutorRunner.Run` của control plane.

### D8 — Test tích hợp theo tiêu chí nghiệm thu (daemon + engine) ✅ đã xong (viết lại theo drain)
- Runner: `internal/runner/terminal_drain_integration_linux_test.go`. Engine: `internal/engine/runner_terminal_drain_test.go`; AC3 dùng thêm `TestSubmitGateResumesSessionWhenResultIsMissing` có sẵn.
- **AC3 đã sửa:** "Có `result` nhưng không có gate → không bị cắt" mâu thuẫn với hành vi của upstream (drain dừng CLI sau 2,5s bất kể gate). AC mới: runner vẫn dừng và báo `Success` nhưng không báo gate. Engine coi là thiếu gate rồi resume cùng CLI session để yêu cầu nộp. Lý do: giữ đúng ngữ nghĩa upstream, và khi đó `-p` đã hết lượt nên CLI không còn làm gì thêm.
- **AC4** (gate của attempt hay node khác) không còn áp dụng với runner, vì runner không đọc gate để quyết định dừng. Engine vẫn chỉ đọc `GateResultPath` của đúng node/attempt.
- **Goal:** Chứng minh từ đầu đến cuối rằng bước treo vì dev server nền được kết thúc theo gate, LOOP sau chạy được, và các hành vi cũ không đổi.
- **Acceptance Criteria (mỗi dòng là một test tự động):**
  1. Runner `concurrency 1`. Task A: CLI giả ghi `result` + gate pass, còn shell setsid giữ sống. Task B xếp hàng. A kết thúc `Success` sau grace. B được claim. Engine đọc gate của A và node chuyển `pass`.
  2. Agent chưa có `result` (CLI còn in output) → không bị cắt trong ≥ 2× grace.
  3. Có `result` nhưng không có gate → không bị cắt.
  4. Gate của attempt cũ (`attempt-1.json` khi đang chạy attempt 2), hoặc gate của node khác → không kích hoạt.
  5. CLI tự thoát bình thường → status và exit code như trước. Không có observation `agent.done_terminated`.
  6. `Engine.Pause` khi task đang chạy (có và không có shell nền) → task `Canceled`, run ở trạng thái pause như hiện nay. Pause trong lúc đang chờ grace → vẫn `Canceled`.
  7. Gate `fail` hoặc `human` → task `Success` (process), engine vẫn áp dụng `fail`/`human` theo gate (không bị báo fail oan vì mã thoát).
- Test chạy được trong CI Linux. Test cần bwrap thì `t.Skip` khi máy không có bwrap.
- **Files:** `internal/runner/agent_done_integration_test.go` (mới), `internal/engine/runner_agent_done_test.go` (mới), có thể dùng thêm `internal/runner/testdata/agent_done/` (script CLI giả).
- **Deps:** D3, D4, D5, D10.
- **Size:** M
- **Lane:** testing
- **Architecture fit:** Khoá hành vi ở ranh giới runner↔engine. Không sửa code sản phẩm. Nếu phát hiện lỗi thì quay lại sửa trong item tương ứng.
- **Ngoài phạm vi:** Test e2e trên runner thật của Bitgert.

### D9 — Lớp phụ A (luật trong prompt) + tài liệu vận hành ✅ đã xong
- Prompt (tiếng Anh và tiếng Trung) trong `appendSubmitGateInstruction`, có test `TestSubmitGateInstructionAsksToStopBackgroundProcesses`. Tài liệu: `docs/runner-agent-done.md`.
- **Goal:** Giảm số lần runner phải dọn, và ghi rõ hành vi mới cùng rủi ro cho người vận hành.
- **Acceptance Criteria:**
  - Phần "Node terminal state is required" (`internal/engine/gate_submit.go`) thêm một câu: trước khi gọi `submit_gate_result`, tắt mọi dev server và process nền mình đã bật. Sau khi nộp, runner sẽ tự dừng chúng sau một khoảng ngắn. Cập nhật test snapshot của prompt nếu có.
  - Tài liệu `docs/local/` hoặc tài liệu runner hiện có mô tả: điều kiện kết thúc, cờ `-agent-done-grace` và biến môi trường, observation và log khi runner chủ động dừng, rủi ro "preview bước sau cần sẽ bị tắt", và việc Pause vẫn là cách can thiệp.
  - Mô tả MR của D4 và D5 có mục "Rủi ro còn lại" (preview bị tắt; docker nếu chưa kiểm chứng).
- **Files:** `internal/engine/gate_submit.go` (chỉ chuỗi prompt), test prompt liên quan trong `internal/engine/`, `docs/runner-agent-done.md` (mới) hoặc file tài liệu runner hiện có trong `docs/`.
- **Deps:** D4, D5 (nội dung tài liệu phản ánh hành vi thật). Cùng file `gate_submit.go` với D3; D3 đã có qua D4.
- **Size:** S
- **Lane:** content / docs
- **Architecture fit:** A chỉ là lớp phụ. Không có logic nào dựa vào việc agent tuân theo luật này.
- **Ngoài phạm vi:** Sửa skill của từng role trong repo khác.

## Rủi ro & nợ kỹ thuật
- **Preview bị tắt:** dev server mà bước sau cần sẽ bị dừng khi bước hiện tại kết thúc. Hướng lâu dài là C (preview do runner quản lý, `docs/proposals/frontend-preview-delivery-lifecycle.md`).
- **Grace 60s chưa được đo:** sau khi D4 và D5 chạy thật, đo khoảng từ `result` đến khi CLI tự thoát rồi chỉnh qua cờ.
- **Docker exec:** chưa chắc huỷ ctx có dừng process bên trong container. D5 kiểm chứng. Nếu không dừng thì mở issue riêng.
- **Polling gate ~1s:** chấp nhận được. Đổi sang inotify nếu có số đo cho thấy tốn tài nguyên.
- **Đường host kẹt vì pipe (có từ trước, cả với Pause):** D4 sửa thứ tự killAll và chờ có giới hạn.
- **Không xử lý:** các run đang treo của Bitgert. Đơn vị đó dùng Pause trên LoopForge.

## Liên quan (plan/proposal/PR trước)
- Plan cũ: run `run-1796316046764320689` (không còn `fix-plan.md`). Bản này thay thế về nội dung; chưa có plan id cũ trong `docs/plans/` nên `supersedes` để trống.
- PR #3 (D1 `ProtocolObserver.Completed()`), D2 activity timestamp (#4), PR #4 (D6 proctree + tracker setsid, D7 `AgentDoneGracePeriod`).
- `docs/proposals/frontend-preview-delivery-lifecycle.md`: liên quan phương án C (để sau).
- `docs/proposals/cli-execution-diagnostics.md`: chẩn đoán thực thi CLI. Observation `agent.done_terminated` nên hiện cùng chỗ với các chẩn đoán này.
