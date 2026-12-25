# 从云机连接私有 Persona Hub

对应 [#157](https://github.com/nwverse/ensemble/issues/157)。Ensemble 不加入网络、不修改访问规则、不创建公网入口。下面的网络设置由 Hub 和网络的主人自己完成。这套流程目前只用模拟的 Hub、登录页和代理测试过，没有在真实云机或真实 Tailscale 网络上验证。

## 先检查，再配对

`link-check` 是独立的小程序，在云机上回答一个问题：从这里能不能连到指定的 Hub。它不带任何凭据，不配对，不改设置，也不读取代理环境变量。每次运行向 Hub 发两个匿名请求（每个 `-closed` 目标还可能让它多连一次 Hub，只建立连接，不发请求），其中 Link 地址的请求预期会被 Hub 拒绝，请勿循环运行，以免触发 Hub 的限流。

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o link-check ./cmd/link-check   # 也可用 darwin、windows
./link-check -hub https://hub.example.com -hub-id <Hub 的 UUID> [-fp <公钥指纹>] [-proxy http://localhost:1055] [-closed <地址:端口>]
```

- `-hub-id` 和 `-fp` 请从 Hub 本机或已登录的可信页面抄写，不要使用检查过程中对方返回的值。Hub 使用自签证书时必须提供指纹；经受信任证书的反向代理访问时不填。
- 不要把配对链接填进来。带查询参数、用户名或密码的地址会被直接拒绝。
- 输出只有结果代码和说明，不含地址、跳转目标或返回内容，可以用于排查。`-json` 输出同样的内容。
- `-closed` 检查的是这台云机能不能到达目标，不只是代理放不放行。使用 `-proxy` 时，先经代理试一次，不通再不经代理直连一次，任意一条路能通就算可达。对 Hub 的检查仍然只走代理。
- `-timeout`（默认 10 秒）限制的是每一次连接。每个 `-closed` 目标最多连接两次，使用 `-proxy` 时最多三次，最后一次用来确认到 Hub 的路仍然通。丢弃数据包的网络会让每次都等满时限。
- 退出码 0 表示没有失败项，1 表示有失败项，2 表示参数不对。

| 代码 | 含义 | 下一步 |
| --- | --- | --- |
| `dns_failed`、`connect_failed` | 这里解析不到或连不上 | 核对地址和出站策略。组织不允许时到此为止，回到手动接入 |
| `proxy_unreachable`、`proxy_failed`、`proxy_tls_failed` | 代理没运行、没响应或证书不受信任 | 检查用户态代理是否在监听 |
| `proxy_refused` | 代理打不开目标 | 可能是名称在代理那边解析不到，也可能是访问规则没放行 |
| `proxy_auth_required` | 代理要求凭据 | 检查不发送凭据。换用不需要凭据的本机代理 |
| `tls_failed`、`no_answer` | TLS 握手没有完成，或连上后没有回应 | 可能是中间设备拦截、端口不对，或 Hub 没在运行 |
| `tls_ok`、`hub_ok` | 证书检查通过，且是你指定的 Hub | 继续看后面的结果 |
| `certificate_untrusted`、`certificate_name` | 证书不受信任或名称不符 | 自签证书请提供指纹，不要关闭校验 |
| `pin_mismatch`、`hub_mismatch` | 对方不是你指定的 Hub | 停止，不要配对 |
| `sign_in_page` | 返回的是网页、跳转或登录网关 | 先核对地址和路径。地址无误时保留原有防护，请 Hub 主人提供 Link 可用的路径 |
| `not_a_hub` | 有响应，但不是正在运行的 Hub | 核对地址和路径前缀 |
| `link_forbidden`、`upgrade_blocked` | Hub 正常，但 Link 的 WebSocket 地址不通 | 检查反向代理的路径、升级和转发头设置 |
| `rate_limited` | Hub 正在限制这个来源 | 等待后再试 |
| `link_open_without_credential` | 不带凭据也能连上 | 停止并检查是谁在响应 |
| `link_refused_without_credential` | Link 地址有响应，并按预期要求凭据 | 可以准备配对。Hub 在处理升级之前就会拒绝匿名请求，所以这不能证明反向代理会转发 WebSocket 升级，也不能证明长连接能保持，两者都要配对后才能验证 |
| `target_not_reached`、`target_reachable`、`target_not_tested` | `-closed` 指定的目标不可达、可达，或没能测试。使用 `-proxy` 时，不可达表示经代理和直连都没连上 | 可达时先处理再配对：经代理可达就收窄访问规则；说明里写着 directly 的是绕过代理直连可达，访问规则管不到，要在云机所在的网络或防火墙里关闭。请用地址而不是名称，并选确实有服务在监听的端口，否则不可达说明不了问题。没能测试不能当作不可达 |

## 直连不通时使用用户态 Tailscale

先确认组织允许这台云机加入网络，不允许就停止。

1. 由网络主人写好访问规则。下面是模板，标签和端口按实际修改。Tailscale 的规则只会放行，不会收回：如果还保留着放行所有设备的规则，这段模板不起限制作用，需要先处理那条规则。

   ```json
   {
     "tagOwners": {
       "tag:persona-guest": ["autogroup:admin"],
       "tag:persona-hub": ["autogroup:admin"]
     },
     "grants": [
       { "src": ["tag:persona-guest"], "dst": ["tag:persona-hub"], "ip": ["tcp:18662"] }
     ],
     "tests": [
       { "src": "tag:persona-guest", "proto": "tcp", "accept": ["tag:persona-hub:18662"], "deny": ["tag:persona-hub:22"] }
     ]
   }
   ```

   给 Hub 设备加标签会改变它的归属，可能影响现有规则。不想改动时，`dst` 改用 Hub 设备在网络中的固定地址。
2. 为每台云机单独创建一次性、临时、带 `tag:persona-guest` 标签、有效期最短的入网密钥。通过云机的保密输入渠道交付。没有这种渠道时停止，不要放进提示词、聊天、环境快照、构建或命令行参数。撤销密钥不会移除已经加入的设备，设备要单独删除。
3. 在云机上以用户态运行，并开启 HTTP 代理。Persona Link 不支持 SOCKS，只开 SOCKS 不够。

   ```sh
   tailscaled --tun=userspace-networking --outbound-http-proxy-listen=localhost:1055
   ```

4. 用 `-proxy http://localhost:1055` 运行 `link-check`，并用 `-closed` 指定至少一个不该连到的目标。经代理不通时，它会再直连试一次：访问规则只约束经代理的连接，如果云机和目标本来就在同一个内网，规则写对了也可能直接连通。
5. 检查通过后，再按[云电脑指南](cloud-computers.md)由主人私下配对。Link 的代理保存在它自己的设置里，服务通常读不到环境变量：

   ```sh
   persona-link proxy http://localhost:1055 --always
   ```

6. 停用时分别撤销 Hub 中的机器和 Tailscale 中的设备，再确认两者都不能重连。

云机里的 Agent 如果和 Link 使用同一个系统用户，就可能读到 Link 凭据，也能使用这个本机代理。访问规则只能限制它能到达哪里，不能把两者隔开。不能接受时不要在这台云机上配对。

## 仍需真实环境验证

- macOS、Ubuntu 和 Windows 云机各自的出站限制、管理员权限和用户态 Tailscale 是否可用。
- 真实 Link 经代理完成配对兑换，以及长连接的保持与恢复。
- 删除设备后无法重连。

参考 [Persona Link 出站代理](https://github.com/nwverse/persona/blob/main/docs/operations/link.md#outbound-proxy)、[Tailscale 用户态网络](https://tailscale.com/kb/1112/userspace-networking)、[Grants](https://tailscale.com/kb/1324/grants)、[入网密钥](https://tailscale.com/kb/1085/auth-keys)。
