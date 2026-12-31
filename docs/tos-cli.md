# TOS CLI 接入：agent 系统查询工具（pagent_tos_cli）

> 2026-12-31。由「能否用 TOS 自带 tos CLI 提升 agent 工具能力」评估落地。

## 1. 为什么走 CLI

31（TOS 7.1.0630-beta）自带官方 CLI `/usr/bin/tos`（TOS CLI 1.0.17，Go 编译），
它是对本地 daemon（web API :8181、StorageManager unix socket）的稳定封装，
`--json` 输出结构干净，覆盖了 pagent 原有 web API 代理（`/api/tos/get` 仅 5
条白名单路径）拿不到的系统事实：磁盘健康/温度、卷用量、阵列、风扇、服务、
共享目录、用户、SSH、系统日志。

## 2. 暴露面（internal/toscli）

agent 只能从**固定只读命令表**里选一个 key，不能传自由参数；argv 由 host 拼
装，`--json` 固定追加，30s 超时，512KB 输出上限：

| key | 内容 |
|---|---|
| `info` | CPU/内存占用、系统/盘温度、风扇转速、运行时间 |
| `fan status` | 风扇模式与转速 |
| `user list` / `shared-folder list` / `service list` / `app list` / `ssh status` / `log view` | 常规系统查询（app list 由 host 过滤掉商店目录，只留已安装） |
| `disk list` / `volume list` / `storage info` / `array list` / `network info` | StorageManager `/var/run/socks/storage.sock`、`/var/api/network-manage.sock`（root:www-data 组可写，见 §4） |

所有会改状态的 CLI 命令（format/delete/reboot/…）**不在表内，构造上不可达**。
策略层把 `pagent_tos_cli` 列入 readTools（任何预设直接放行）；tool_call 仍走
`/api/bridge/policy` 门与规则/grant，与其它工具一致。

## 3. 凭据与会话（不在 pagent 内存任何密码）

CLI 自身支持缓存的登录会话（`~/.tos/session.json`）。部署时做**一次性**登录，
此后 pagent 进程与 pi 子进程的环境里没有任何 TOS 凭据：

```sh
# pagent 账号：常规命令（info/fan/user/…）
sudo -u pagent env TOS_USER=<管理员> TOS_PASS=<密码> /usr/bin/tos login
# root：storage 家族（sudo 会切 HOME=/root，root 也要有自己的会话）
sudo sh -c 'TOS_USER=<管理员> TOS_PASS=<密码> /usr/bin/tos login'
```

会话过期后工具会返回可操作的提示（重新以对应用户 `tos login` 即可），不会静
默降级或假报数据。

## 4. StorageManager 通道（组权限，非 sudo）

pagent.service 按 TOS 7 评审要求带 `NoNewPrivileges=true`，**sudo/setuid 在服
务子进程里一律被内核拒绝**。存储家族的 unix socket（`/var/run/socks/storage.sock`、
`/var/api/network-manage.sock`）是 `root:www-data 0660`，所以走组权限：

```sh
usermod -aG www-data pagent   # 部署脚本幂等执行；重启服务后生效
```

服务账号以组身份直连 socket，daemon 认证用 §3 的缓存会话——全程不提权、
NNP 保持开启。曾评估过 sudoers NOPASSWD 精确 argv 白名单方案，被 NNP 否决
（sudo 报 "no new privileges" flag is set）。

## 5. 调用链

```
pi 工具调用 pagent_tos_cli {command: "disk list"}
  → bridge 策略门 /api/bridge/policy（owner 归属，见 rpc.go Owner 修复）
  → host POST /api/tos/cli（bridge token 在 authz.BridgeAllowed 白名单内）
  → toscli.Lookup（非表内 key 直接 400）
  → toscli.Run（固定 argv；root 项前置 sudo -n；超时/输出上限/JSON 校验）
  → 原样回传 JSON（app list 先过滤）
```

## 6. 已在 31 上完成的设置（2026-12-31）

- `/home/pagent` 补建并归属 pagent（此前缺失，CLI 会话无处落盘）
- pagent 与 root 两个会话各执行过一次 `tos login`（liyong / 管理员口令）
- pagent 已加入 www-data 组，免 sudo 直连存储 socket，实测 disk/volume 查询
  返回健康与温度；sudoers 方案已废弃并清理
- pi/jiti 扩展缓存在 `/tmp/jiti`（按路径哈希、不看内容）：**更新 bridge 后必须
  清掉该目录再重启服务**，否则子进程加载旧编译产物（031 部署脚本已处理）
