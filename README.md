# 热点管理面板

v1.19.57：自检自己的误报修掉了——安卓 `tc` 的「Android does not support qdisc」噪声会让限速项误报 WARN；`cmd notification` 在 Android 11 没有查询子命令，改成查 `post` 能力；无线调试走 TLS/mDNS 时 5555 不监听是正常的，改成看 `adbd` 是否在跑；熄屏时「显示状态 / 背光节点」不再报 WARN（那是正常省电状态）；耗电诊断只读缓存，不再顺手跑一次 `dumpsys batterystats`（自检从 8 秒降到 2 秒级）。
v1.19.56：新增「功能自检」。系统栏一张卡，点一下把面板所有功能面各做一次只读探测——运行环境、热点、网络策略、手机、场景、屏幕、推送、电源、开发者调试、服务与数据，逐条给 OK / WARN / FAIL / SKIP 加耗时；配「复制日志」和「下载 .txt」，出问题直接把那段贴出来就行。自检绝不启停热点、不改配置、不发推送、不亮屏。接口 `POST /api/selftest`（GET 也行，`?format=txt` 拿纯文本）。
v1.19.55：手机画面能真的点了。熄屏（Dozing / Display OFF）时安卓的 InputDispatcher 会把触摸直接丢掉，`input tap` 照样返回 0，所以原来点上去一点反应都没有也不报错；现在点按/滑动/按键/输入文字之前都会先补一次唤醒，再注入。另外鼠标按住拖动等于滑动（松手才发），不再只有那几个预设滑动手势。
v1.19.54：推送通道从 7 种扩到 16 种。新增 Gotify、钉钉机器人（支持加签）、飞书机器人（支持签名校验）、PushPlus、WxPusher、PushDeer、Discord、Slack、Pushover；通道上限从 8 条提到 12 条，可以同时开一堆互不干扰。前端表单改成表驱动，加通道只要加一行。
v1.19.53：`POST /api/scene` 现在拒绝带未知字段的请求体（比如把 `{"op":"add","rule":{...}}` 错发到它），原来这种调用会被静默接受，把定时规则、定位围栏、报时设置整份清零。加删单条规则请用 `/api/scene/rule`。

v1.19.52：热点关着、但 10 分钟内就有定时规则要触发时，也持有 wakelock（reason 会写成「定时规则「夜间」07:30 要触发，先撑着别睡」）。原来夜间规则把热点关掉后就放锁，内核一进 suspend，定时器全停，早上该开热点的那一下根本不会发生。

v1.19.51：看门狗再修两处。放锁时把 `wake.owner` 写成 `0`（上保险）而不是删文件——删了之后「复用同一个看门狗」的判据就失效，反复放锁/持锁又会堆 sh 进程；复用判据改成只看 `wake.pid` 里那个 PID 活不活。另外 `wakelock.log` 原来记的是「拉起看门狗的时刻」，看起来像误报，改成解锁那一刻的真实时间。

v1.19.50：看门狗去重与补开。原来只记「有没有看门狗」不记 PID，每次「放锁→再持锁」都会多拉一个 sh 循环（真机两小时攒了三个）；而且已持锁时打开「进程被杀自动解锁」不会立刻生效。现在脚本把自己 PID 写进 `wake.pid`，靠「PID 活着 + owner 仍指向本进程」复用，不再堆积，已持锁时打开守护也会立即拉起。

v1.19.49：修 wakelock 误判。往 `/sys/power/wake_unlock` 写一个当前没被持有的锁名，这颗内核返回 `EINVAL`，原先「启动先无条件解锁」因此必然失败、被判成系统不支持。现在先读 `/sys/power/wake_lock` 确认名字真的在，再去解；持锁后回读校验，写成功但节点里没出现就当没拿到锁。

v1.19.48：治「息屏后后台被冻住」这个根因。手机进 suspend 之后所有定时器停表，5 秒一轮的采集、15 秒一轮的场景、整点报时、上游探测会一起停——真机日志里出现过整进程被挂 32 分钟（`dt 合计 0.05s / 墙钟 1947s`）。现在热点开着时持有 partial wakelock（写 `/sys/power/wake_lock`，只挡 suspend，不点亮屏幕、不阻止 CPU 降频）；「场景」栏新增「后台防冻结」卡片：开关、三种持锁时机（热点开着 / 有设备在线才持 / 常驻）、保命电量（低于就放锁）、进程被杀由看门狗自动解锁（防残留耗电），并显示"被冻住几次 / 累计多久 / 最长一次"当证据。同时新增「开发者与调试」卡片（系统栏）：开发者选项、USB 调试、无线调试三个开关默认全开，改完立即写 `settings global`，面板启动后还会自动维持（重启/开机仍有效）；老式 `adb tcpip` 端口单独一个按钮，改端口会重启 adbd、连接断几秒。顺手修了冷启动 APN 首次要 10 秒的问题：盘上缓存先顶着，后台再补读。e2e 328 → 356 项。

v1.19.47：APN 卡片在面板刚重启时是坏的——`<select>` 里一个 option 都没有，页面上只剩一个小方块加一条横线，看着像控件崩了。现在先塞一个「读取中…」占位、失败时写「读取失败，点重新读取」，切到"手机"栏时如果还是空的会自动补读一次（后端冷启动读 APN 要几秒，首屏经常来不及）。

v1.19.46：真机连上之后抓到的两个"数据其实是假的"问题——① 手机曲线的信号线**恒为 0**：`CachedSignal()` 把 `data["signal"]` 当成 `map[string]any` 断言，实际存的是 `Signal` 结构体，断言永远失败，于是 rsrp 一律返回 0，那条"信号"线整条贴在底线上。改成按 `Signal` 取值并检查 `OK`。② 曲线会把断档连成直线：手机息屏后系统冻结后台进程，采集循环能停 8 分钟（日志里有一次投屏节拍 `dt 合计 1947 秒`，说明整个进程被挂了半小时），面板却用一条直线把空洞连过去。现在间隔超过 2.5 分钟就断开，图例里直接写"断档 N 处（息屏时进程被冻结）"；另外打开"手机"栏时会补采一个点，不用等下一分钟。

v1.19.45：真机上暴露的两个显示问题——① 手机状态曲线只有线没有刻度，"6 小时"里那条线到底对应几点、电量是几成，全靠猜；现在横轴按 4 段标出 `HH:mm`、纵轴标 0/50/100%，采样不足 3 点时会直接写"5 分钟后就能连成线"，不再是一条悬空的绿线。② 卡片被同一行的长卡（比如移动信号）拉高，电量分级告警、充电温控、脚本接口 Token 里全是几百像素的空白；`.grid` / `.phone-grid` 改成 `align-items:start`，每张卡只占自己内容的高度。顺手把"2 小时"这类区间按钮的换行修掉（`white-space:nowrap`），系统栏"权限与能力"里没开热点时的 `未识别接口` 改成 `热点接口未开`。

v1.19.44：把面板补齐成一个"能当路由器用"的东西——① 新设备接入/离开的全部通知改走统一推送（以前只有系统通知，ntfy/Bark/Server酱/Telegram/企业微信/webhook 全被绕过），并新增「设备离开」通知开关 `notify_leave`；② 日志按 2 MB 自动轮转，长期跑不会再涨到几十 MB，且日志检索会把 `.1` 那份也一起搜；③ 每设备日流量配额 `POST /api/router/quota {"action":"set|remove","mac","daily_mb","act"}`，超额动作三选一：限速 512/256、断网、踢下线，同一设备同一天只触发一次；④ 电量 / 温度 / 信号分钟级历史 `GET /api/phone/history?minutes=720`，24 小时滚动、每 5 分钟落一次盘，面板画三条线并把充电时段刷底色；⑤ 上游断网守护（热点开着每 N 秒 ping 一次，连续失败算断，断了念"上游网络已断开"、恢复念"上游网络已恢复"）；⑥ DHCP 租约 `GET /api/router/leases`（读 dnsmasq 租约文件，读不到就说读不到）；⑦ 最大连接数 + 超员自动踢最久空闲的那台（`max_clients` / `kick_idle`）；⑧ 面板自更新 `GET/POST /api/update`（下到 `hotspotd.new`，可选 sha256 强校验，覆盖前留 `.bak`，重启进程生效）；⑨ API Token（`Authorization: Bearer`）给脚本 / Home Assistant 用，不用再模拟登录拿 cookie；⑩ 整包备份 / 还原 `GET /api/backup/export` / `POST /api/backup/import`（zip 只认白名单文件名，带路径的条目一律拒收）；⑪ 投屏补长按 / 双击 `POST /api/screen/gesture`、存当前帧 `POST /api/screen/save` 与截图列表。单测 +4、e2e 277 → 328 项。

v1.19.43：四处"像路由器"的补强——① 截图（MJPEG）画质三档 `POST /api/screen/quality {"level":"high|medium|low"}`（720/540/360 宽，选中的档位落盘，重启还在）；② 流量分钟级历史 `GET /api/router/history?minutes=180`，后端按分钟结桶留 24 小时，面板画成上行/下行面积图，峰值按 B/s 标注；③ 日志检索 `GET /api/log?q=关键字&level=err|warn|speak`（先筛后截断，能看到"匹配 N / 扫描 M 行"）；④ 配置导入导出 `GET /api/config/export` / `POST /api/config/import`（合并语义，只认白名单里的键，`path` 这类内部字段进不来）。单测 +4、e2e 247 → 277 项。v1.19.44：定时关热点前 1 分钟先播报+推送「热点还有 1 分钟关闭」，到点真关了再念一句「热点已关闭」；投屏帧率 4 → 6（单帧 150ms，4fps 的 ticker 会丢帧，6fps 才追得上，观感明显顺一档）。`/api/phone/{alerts,charge,tempguard,smart}` 改成"以现有配置为底再叠加请求体"——以前 `POST {}` 或只传一个字段，会把没传的项按零值写进去（告警被关掉、emergency 变 0、充电冷却变 0 分钟导致反复充停）。e2e 加了 5 条部分更新断言（241 → 246 PASS）。v1.19.30：修分栏的致命 bug——标签按钮自己也带 `data-tab`，被当成卡片一起隐藏了，结果整条栏只剩"总览"一个按钮（选择器加 `:not(.tab)` 排除）。v1.19.29：面板拆成 7 个分栏（总览 / 热点 / 网络策略 / 手机 / 场景 / 屏幕·推送 / 系统），不再是一条长页；标签栏吸顶、手机上可横向滑，选中的栏记在 localStorage 也能用 `#phone` 这种锚点直达；电量告警时"手机"标签上点个小黄点。切走"屏幕"栏会自动停掉实时画面，不让编码器在后台空转。v1.19.28：熄屏时投屏编码器不再 5 秒 fork 一次 `screenrecord`（每次起来才发现"还是黑的"，通宵白烧电）——改成 20 秒看一眼，没人看实时画面就 30 秒；熄屏也不再计入 `restarts` 那个"故障次数"。v1.19.27：双卡机型"蜂窝备用"不再显示成 `LTE,Unknown`、运营商末尾挂逗号（`getprop gsm.network.type` 在双卡上是逗号拼的两路值，第二路没插卡就是 Unknown/空）——按逗号拆开、丢空值和 Unknown、去重后再拼。v1.19.26：点亮屏幕的调用全部收敛到 `wakeScreen(tag)`，日志里直接写"点亮屏幕[投屏带wake 192.168.43.1 app]"这类来源，再出现"手机自己亮了"能一眼查出是谁点的。v1.19.25：改完告警阈值/充电档位后立刻能在 `/api/phone` 看到新值（配置项就地覆盖，不必等硬件采集那 2~9 秒跑完）；顺带消掉"配置刚保存时 `/api/phone` 又同步卡一下"。v1.19.24：修"热点明明是开的（wlan1 有 IP），改白名单/隔离/DNS/端口转发却回`未识别热点接口，策略未下发`"——热点口探测把"没探到"也缓存了 20 秒，刚开热点那半分钟里策略全落不下去；现在"探到"缓存 20 秒、"没探到"只缓存 3 秒，并且开/关/重启热点会主动清缓存。v1.19.23：`/api/router/allow` 加/移除白名单后有明确回执（以前只回 `{"ok":true}`，面板弹空提示），并且当前不是白名单模式时会明说"暂不生效"。v1.19.22：信号卡补上小区信息（频段/带宽/CI/PCI/TAC、数据与语音注册状态、漫游、5G 的 nrState 与可用性）——"数据"那行以前一直是空的，因为一加 8T 上根本没有 `gsm.data.state` 这个属性，改从 `mDataRegState` 取；信号格从 5 格改回 4 格（安卓 level 就是 0~4，以前 4 格信号只亮 4/5）。v1.19.21：整点报时补上时段（18:46 以前念成"6 点 46 分"，早晚不分；现在是"晚上 6 点 46 分"）；所有 POST 接口接受空请求体（`/api/hotspot/start` 不带 body 不再回 400"请求体解析失败"）。v1.19.20：/api/phone 改成"先给旧数据、后台补新的"（真机重新采集要 2~9 秒，以前每 3 秒卡一次）；/api/clients GET 直接返回设备列表（原来回 404 只教你写路径）。v1.19.19：投屏的亮屏改成"只有你亲手点「实时画面」才亮"（`?wake=1`），且只发 KEYCODE_WAKEUP、不再 `wm dismiss-keyguard` 抹锁屏；自动重连/换画质一律不点亮。v1.19.17：投屏不再偷偷点亮屏幕——原来每次起 screenrecord 都会 `input keyevent 224` + `wm dismiss-keyguard`，谁连着投屏流就把手机点亮过一次，这正是"老搞我手机亮屏"的主因；熄屏时直接返回"先点唤醒"，并把重试间隔放到 5 秒。v1.19.16：ACL 模式传非法值不再静默当成 off（回 400 并给出合法值）；whitelist / blacklist 别名归一正确（原来 whitelist 被当成黑名单）；进程启动即预热电量/信号/APN，打开面板第一屏不再是空的（原来首调 6~7 秒）；息屏常显（AOD）时面板显示"息屏常显"而不是"已熄屏"。v1.19.15：/api/phone 改走 3 秒快照，并把配置版本号绑进缓存（改完配置立刻能读到新值，不会先显示旧值三秒）；信号采集从 5 次 getprop 合成 1 次（省 300~500ms）；/api/clients 不带斜杠时回 JSON 而不是 301。v1.19.14：修"热点被系统自动关闭后，面板永久认为它开着、点开启只回已在运行"（开关状态缓存改为 2 秒过期）；热点 SSID / 频段读不到时用系统配置兜底；clients 永远返回数组。v1.19.13：投屏单帧改走 raw 截屏 + Go 侧下采样 JPEG（740ms → ~150ms，帧率 2 → 4），APN 列表缓存 30 秒（/api/phone 从 3s 降到 0.3s）。v1.19.12：修"关黑屏后背光又被补一刀写成 0"的竞态（写背光在锁外撞上关闭），恢复前再复查一次状态。v1.19.11：黑屏不再为"进模式"而点亮屏幕、屏幕熄着时直接拒绝；任何失败路径都把 stay_on / 息屏超时 / 亮度完整还原。v1.19.8：自动场景（定时 / 定位围栏 / WiFi 触发 / 开机自启）+ 省电调频 + 耗电诊断。
热点口的识别改成"名字白名单 + 运行时补探"：接口名不像 `softap0` / `ap0` / `swlan0` / `wlan1` 的一律不认，热点关着时不再把手机上的虚拟网口（比如一加 8T 的 `Meta`，172.20.0.1/30）当成热点，也就不会再出现"热点关着面板显示已开启、客户端和流量全挂到它上面"。
同批修的三处：热点关着时邻居表里家里 WiFi 的设备不再被当成本热点客户端；认不出热点口时按"没开"显示而不是"未知"；`/api/` 下拼错的接口回 JSON 404，不再回一整页 HTML。
把安卓手机的热点当成一台路由器来管。安装后以 root 常驻后台，手机开热点，笔记本/平板浏览器打开面板就能改 SSID、踢设备、限速、封禁，给设备起好记的名字，设个「N 分钟后自动关热点」，并实时看流量曲线和手机状态。

模块只做一件事：**让 root 能力真正落到规则上**。普通 App 只能看，这里能改。

---

## 一、安装

1. Magisk（或 KernelSU / APatch）里刷入 `hotspot-panel-magisk-v1.2.1.zip`
2. 重启手机（模块在 `late_start` 阶段自动启动）
3. 打开 Magisk → 模块 → 热点管理面板 → 点「操作」，会打印面板地址和口令
4. 浏览器访问 `http://<手机IP>:8080`，输入口令

首次启动会在 `/data/adb/hotspot-panel/config.json` 生成随机口令和签名密钥（0600，仅 root 可读）。

---

## 二、能力对照

| 功能 | 实现方式 | 依赖 |
| --- | --- | --- |
| 开关热点 | `cmd wifi start-softap` / `stop-softap` | shell 权限，模块天然满足 |
| 改 SSID / 密码 / 频段 | 同上，失败自动重试紧凑写法 `-b5` | 部分 ROM 阉割该命令 |
| 客户端列表 | `dumpsys tethering` 的 `ClientInfo` + `ip neigh` 兜底 | — |
| 主机名 | `dumpsys tethering` 的 `hostname` 字段 | 系统未给名时显示「未知设备」 |
| 信号 / 单设备流量 | `iw dev <iface> station dump` | 需要 root（net admin） |
| 踢设备 | `iw dev <iface> station del <mac>` | 需要 root；设备会自动重连，配合封禁才彻底 |
| 按 MAC 封禁 | 自建链 `HOTSPOT_BLOCK` + `iptables -m mac --mac-source -j DROP` | 需要 root + iptables |
| 下行限速 | `tc htb` + `u32 match ip dst` + `police` | 内核需 `sch_htb` |
| 上行限速 | `tc ingress` + `flower src_mac` + `police` | 内核需 `cls_flower`，失败会降级 |
| 一键全局限速 | 把所有在线设备写进 `limits` 后一次重建 tc | 同上；新设备接入时自动补规则 |
| 限速跟随 IP | 每次采样比对设备 IP，变了就重建 `u32` 规则 | 防止 DHCP 续租后限速静默失效 |
| 设备备注 | `config.json` 的 `names`，只在面板显示 | — |
| 新设备提示 | 记录每个 MAC 首次出现时间，10 分钟内标「新」并弹提示 | — |
| 定时关闭热点 | 进程内定时器到点调 `stop-softap`，面板倒计时 | 面板重启会丢失该计划 |
| 手机状态 | `dumpsys battery`、`/proc/meminfo`、`/proc/loadavg`、`thermal_zone`、`cpufreq` | — |
| 上行网络 | `cmd wifi status` / `dumpsys wifi`（WiFi 中继）、`gsm.network.type`（蜂窝） | — |
| 电量分级告警 | 后台 30 秒采样 `dumpsys battery`，按偏低/很低/告急三档分级推系统通知 | `cmd notification post` |
| 移动信号 | `dumpsys telephony.registry` 解 LTE 段 RSRP/RSRQ/SINR + `getprop` 运营商与制式 | — |
| APN 查看与切换 | 按卡分组列出 APN（带 subId 与卡名）；切换是把目标 APN 的字段抄进 preferapn 那一行，回读后再重拨，用 `dumpsys connectivity` 的 `extra` 二次校验 | `preferapn` 是只读视图，直接 update 会被静默丢弃；Android 10+ 跨运营商查不到 |
| 系统热点对照 | 优先读 `WifiConfigStoreSoftAp.xml`（含明文密码、最大客户端、自动关闭），读不到再解析 dumpsys（兼容大块与逐行两种格式） | Android 12+ 若 XML 被加密，只能拿到 dumpsys 那部分字段 |
| 充电保护 | 自动探测可写的停充节点，到上限写停、降到下限恢复 | 需要内核暴露 `charging_enabled` 等节点 |
| 自定义播报 | `POST /api/sound/speak` 传任意文字，App 侧 TTS 念出来；没装 App 时降级为通知 | 真朗读依赖系统中文 TTS 引擎 |
| 整点报时 | 后台 5 秒一跳看表，整点/半点触发；App 在装则走广播，否则 tinyplay/stagefright/通知音 | 朗读时间需装 App 且系统有中文 TTS |
| 客户端隔离 | 自建链 `HSP_ISO`：`-i wlan1 -o wlan1 -j DROP`，挂在 `FORWARD` 第 3 位 | 需要 root + iptables |
| 白 / 黑名单 | 自建链 `HSP_ACL`：黑名单逐 MAC `DROP`，白名单逐 MAC `RETURN` + 末尾整接口 `DROP` | 同上；只覆盖 IPv4 |
| 端口转发 | `nat` 表 `HSP_FWD`：`DNAT` 到内网客户端，最多 16 条 | 同上 |
| DNS 劫持 | 同一条链上把 UDP/TCP 53 端口改写为指定 DNS | 客户端用 DoT/DoH 时绕不过 |
| 按客户端流量账 | 自建链 `HSP_CNT` 按 IP 双向计数，`-x` 读精确字节，跨日只清今日 | 同封禁，需 root |
| 接入记录 | 进程内状态机 + `events.json`，首轮不刷屏、离开 45 秒宽限 | — |

能力探测在启动时跑一次，拿不到的能力会在面板里置灰，不会假装成功。真机上排查优先用面板的「导出诊断」，里面带着每一项的原始报错。

---

## 三、目录结构

```
/data/adb/modules/hotspot_panel/     模块本体（卸载即删）
├── module.prop
├── customize.sh                     安装时按 $ARCH 只留一份二进制
├── post-fs-data.sh                  建 /data/adb/hotspot-panel，清 stop 标记
├── service.sh                       守护：等开机完成 → 启动 → 异常拉起
├── action.sh                        Magisk「操作」按钮
├── uninstall.sh                     清进程 / 封禁链 / 限速
├── bin/hotspotd                     单文件静态二进制（arm64 或 armv7）
└── src/                             Go 源码与内嵌前端（可自行改）

/data/adb/hotspot-panel/             运行数据（卸载保留）
├── config.json                      口令、热点配置、限速表、封禁表（0600）
├── hotspotd.log                     面板日志（轮转到 .1，单文件上限 2MB）
├── stdout.log                       Go 进程 stdout
├── service.log                      守护脚本重启记录
├── action                           一次性动作标记
└── stop                             存在即停止守护
```

---

## 四、配置项

直接改 `config.json` 后重启面板（面板里也能改开机自启和采样间隔）：

| 字段 | 说明 |
| --- | --- |
| `panel_password` | 面板口令，改完立即生效 |
| `panel_secret` | cookie HMAC 密钥，改了所有人要重新登录 |
| `auto_start_hotspot` | 开机后若热点未开，按 `hotspot` 配置自动开 |
| `port` / `listen` | 监听端口与地址，默认 `0.0.0.0:8080` |
| `poll_seconds` | 采样与推送间隔，1–10 秒 |
| `hotspot` | `ssid` / `security`（open、owe、wpa2、wpa3）/ `password` / `band`（2、5、6、any） |
| `limits` | 按 MAC 的 `{down_kbps, up_kbps}`，重启后自动重放 |
| `global_limit` | 上次「应用到全部」的值，仅用于面板回填 |
| `names` | 按 MAC 的备注名（最长 24 字），只影响显示 |
| `blocked` | 封禁的 MAC 列表，重启后自动重放 |
| `phone_alerts` | `enabled` / `warn` / `critical` / `emergency` / `renotify_min`，默认 开、30、15、5、15 |
| `charge_guard` | `enabled` / `stop_at` / `resume_at`，默认 关、80、75；恢复下限必须低于停止上限 |
| `chime` | `enabled` / `on_hour` / `on_half` / `quiet_from` / `quiet_to` / `speak_time` / `tick`，默认 开、整点、静默 23→7 |
| `router` | `isolation` / `acl_mode`（off、black、white）/ `allowed` / `forwards` / `dns` / `notify_join` / `schedules`，见第六点六节 |

---

## 五、手机信息与智能控制

面板里的「手机信息与智能控制」卡把手机自身状态接进来，不需要装任何 App：

![手机信息卡](docs/phone-card.png)

**电量分级告警。** 后台每 30 秒读一次电量，按三档判定：偏低（默认 30%）、很低（15%）、告急（5%）。跨档立即发通知，同档按「重复提醒间隔」再发一次，告急档间隔自动压缩到不超过 5 分钟；电量回到正常档会补一条恢复通知，不会一直刷屏。通知走 `cmd notification post -S bigtext`，模块和 App 都不需要常驻通知通道。

**移动信号。** 从 `dumpsys telephony.registry` 的 `mSignalStrength` 行解 LTE 段，面板显示 5 格信号条和 RSRP/RSRQ/SINR 原始值，配个运营商、制式、数据连接状态、SIM 状态。解析时先定位 `mLte=` 段再匹配，否则会先命中同一行里 CDMA 的空值。

**APN 查看与切换。** 多卡机按卡查：先读 `siminfo` 拿每张卡的 subId 与卡名，再按 `numeric` 逐卡查 `carriers`，合并后按下拉框里的 `[卡名] APN` 前缀显示。这样不会把另一张卡的 APN 混进来——同一运营商两张卡时，只按 numeric 查必然选错卡。

切换的写法是在真机上试出来的，原来的四条路径全部被证伪（一加 8T / ColorOS / Android 11）：

1. `content update .../carriers/preferapn`：**静默丢弃**，无输出、无异常、数据不变
2. `content insert` 同一 URI：同上
3. `content update .../preferapn/subId/<id>`：同上
4. `settings put global preferred_apn`：该机这项本来读出来就是 `null`，系统根本不读

`content call --method setPreferredApn` 返回 `null`；直接改 `current` 字段也会被 DataConnection 在运行时改回去。

真正生效的做法：`preferapn` 就是 `carriers` 表里 `current=1` 的那一行，**把目标 APN 的字段（apn/name/type/protocol/roaming_protocol/user/password/proxy/port/server）抄进这一行**。写完 `preferapn` 立刻跟着变，再 `svc data disable/enable` 触发重拨，最后从 `dumpsys connectivity` 里读 `extra:` 确认拨号真的换成了新 APN——这条证据比「命令返回 0」硬得多。

全部失败时把每一步的命令、退出码、首行输出一起返回，面板直接展示；点「诊断」还能拿到 preferapn 原文、settings 值、siminfo、运营商数值、数据连接状态和一串针对性建议（例如「preferapn 是只读视图，别直接 update」）。

![APN 诊断](docs/apn-diag.png)

**系统热点对照。** 面板上的「热点配置」是模块自己的 `config.json`，系统实际跑的是另一套配置，两者可能不一致（改了没保存、或者系统侧被别人改过）。读取分三档，按可信度从高到低：

1. `WifiConfigStoreSoftAp.xml`：Android 11+ 的明文落点，路径依次试 `apexdata`、`/data/misc/wifi`、`/data/vendor/wifi`。里面 SSID、**明文密码**、频段、信道、最大客户端、自动关闭、闲置超时全都有，是最准的一路。
2. `dumpsys wifi` 的逐行格式：ColorOS 一类 ROM 用这种（`mApConfig.SoftApConfiguration.SSID: xxx`、`mBand: 1`、`SoftApInfo{frequency= 2462}`），没有密码，但 SSID/频段/信道准；中心频率会换算成信道号。
3. `dumpsys wifi` 的 `SoftApConfiguration{...}` 大块格式：AOSP 原生与模拟器用这种。

另外修正了 `SecurityType` 的映射：`1` 是 WPA2_PSK 而不是 WPA3（旧版本写错了），真机上「SecurityType=1 且有密码」就是 WPA2。

面板顶部显示系统实际配置，不一致标黄提示「保存一次才会写进系统」。密码默认掩码，点一下才显示明文——这是本机面板，密码本来就属于机主。

![系统热点对照](docs/softap-sys.png)

**设备信息的三处实测修正（1.8.0）。** 在 OnePlus 8T / Android 11 上，原实现读出来的值都是错的：

- **存储全空**：`df -k /data` 的 Mounted on 一列未必是 `/data`（overlay 设备上会显示 `/system/etc/hosts`），按 `/data` 匹配一条都命中不了，总量/用量/百分比全 `null`。改成只认「第一列是 `/dev/` 设备、第五列带 `%`」的数据行，老格式保留兜底。
- **温度 383.6℃**：`/sys/class/thermal` 里混着电池的电压、电流、电量档位——`pm8150b-vbat-lvl0:3836` 按温度除以 10 就是 383.6℃，`soc:74` 会被当成 74℃ 抢走「最高温」。现在按 zone 名排除 `vbat/ibat/bcl/vph/soc`，再按 -40~120℃ 过滤，真机最高温回到 39.8℃（`pm8150l_tz`）。
- **运营商带逗号**：多卡机的属性是逗号拼成的一串（`CHN-UNICOM,` / `LTE,Unknown` / `LOADED,NOT_READY`），直接 `TrimSpace` 会把逗号和空槽一起塞进界面。现在取第一个有效段，三卡机显示 `CHN-UNICOM · LTE`。
- **时间差 8 小时**：安卓 root 进程没有 `/etc/localtime`，Go 的 `time.Local` 会退化成 UTC，日志和「上次/下次报时」全比手机状态栏慢一个时区。现在启动时读 `persist.sys.timezone` 校正 `time.Local`，并内嵌 `time/tzdata`，不依赖系统里的 zoneinfo 文件。

另外顶部标题在面板配置为空时会退回系统实际 SSID，不再显示「未命名热点」。

**充电保护。** 停充的方式各家 ROM 不一样，所以启动时依次探测 `charging_enabled`（0=停）、`input_suspend`（1=停）、`batt_slate_mode`、`charge_disable` 四个候选节点，探测时读写回原值验证真的可写，不改实际状态。到上限写停充值、降到下限恢复，当前有没有被停记在状态里给面板显示。一个可写节点都探测不到时面板直接显示「本机没有可写的停充节点」，不会假装生效。

**为什么加了「最短间隔」（1.9.0）。** 只靠「80% 停、75% 恢复」两个阈值，实际用起来会在阈值附近来回充断：停充瞬间电池电压从 4.3V 掉到 4.0V 附近，BMS 会把百分比重算下来（80 变成 76~78），老逻辑一看「低于恢复线」立刻又充；快充几分钟就冲回 80 再停，一晚上能来回十几次，对电池比一直充着还糟。

现在 `charge_guard` 多一个 `min_interval_min`（默认 10 分钟，可调 1~180）：**任何一次停充或恢复之后，冷却期内不再执行相反动作**，哪怕电量越线也只把原因写进状态。判断逻辑抽成了纯函数 `decideCharge`，用哨兵时间戳直接测边界（9 分 59 秒不动、满 10 分钟才动），另有一条两小时模拟确认振荡被压住。

顺手补了两个会让保护「看着开了其实没开」的漏洞：

- **系统把开关改回去**：有的 ROM 看到「在充电但电流为 0」会自己把 `charging_enabled` 写回 1，而旧逻辑 `stopped=true` 之后就不再写节点，于是电量一路涨到 100。现在每轮都核对节点实际值，被改回就重写，并把重写次数显示在面板上（`rewrites`）。
- **重启后状态丢失**：`stopped` 只是内存布尔，进程重启后默认 false，可节点上还停在「停充」。这时电量如果在 76~79 之间就不会触发任何动作，手机一直充不进去，面板却显示「未停充」。现在探测到节点后先读实际值回填状态，并按「刚停充」给一个完整冷却窗口。

状态里新增 `min_interval_min`、`last_stop_at`、`last_resume_at`、`cooldown`（还剩多久）、`rewrites`、`hint`，面板那行直接显示「当前已停充 · 刚停止充电，冷却中，还差 7 分 12 秒才允许恢复」。老配置文件里没有这个字段，读出来是 0，加载时会自动补成 10 分钟，升级不用手动改。

接口：`GET /api/phone`（电量/信号/告警状态）、`GET /api/phone/deep`（深度诊断，`?force=1` 绕过 15 秒缓存）、`GET|POST /api/phone/apn`（列表与 `{"id":n}` 切换）、`GET /api/phone/apn/diag`（APN 排障快照）、`POST /api/phone/alerts`、`POST /api/phone/charge`（`{"enabled","stop_at","resume_at","min_interval_min"}`）、`POST /api/phone/notify`（测试通知）。采集带 3 秒缓存，`/api/state` 每秒推送不会把 dumpsys 拉爆。

---

## 六、整点报时

![整点报时卡](docs/chime-card.png)

到点响一下，顺便把时间念出来。后台每 5 秒看一次表，整点误差控制在 5 秒内；同一分钟靠 `minuteKey` 去重，不会因为轮询把整点响两遍。静默时段支持跨午夜（`quiet_from > quiet_to` 就是跨午夜，起止相同表示不设静默）。

发声不是一条命令就能搞定的事，按可靠性排了三档，面板里「发声通道」直接显示当前会用哪一档：

1. **App 在装**（`pm path com.hotspot.panel` 有输出）→ `am broadcast -a com.hotspot.panel.CHIME -p com.hotspot.panel --es text "现在时间 12 点整"`。App 侧的 `ChimeReceiver` 用 `ToneGenerator` 出「滴—哒」两声，再用系统 TTS 把时间念出来。念的时间是自己拼的，不是 TTS 读数字，避免「十二点零分」这种播放腔。
2. **有命令行播放器** → `tinyplay chime.wav -D 0 -d 0`（tinyalsa）或 `stagefright -a -p chime.wav`。WAV 是代码现场算出来的 8kHz 单声道「滴—哒」，约 8KB，落在 `/data/adb/hotspot-panel/chime.wav`，不依赖任何外部素材。
3. **兜底** → `cmd notification post`，靠系统通知音响一声，通知栏也能看到时间。手机静音时这一档不响。

几条已知边界：媒体音量决定响不响、多响（ToneGenerator 走 `STREAM_MUSIC`）；系统没装中文 TTS 引擎时只响滴答、不念时间，App 侧会打一条 WARN 日志而不是崩；App 的广播接收器是 `exported` 的，因为模块要以 shell/root 身份发不起床的显式广播，代价是别的应用也能触发一声报时——只是发声，不涉及任何权限或开关。

接口：`GET /api/sound`（配置 + 上次/下次/通道探测）、`POST /api/sound`（改配置）、`POST /api/sound/test`（立即试听，返回实际走的通道）。

### 念任意一段文字

报时的「时间文案」和「发声通道」拆开了：`text` 本来就是个自由字符串，所以顺手把「念一句你指定的话」也做到接口层——这就是后面接 TTS 的接缝。

```
POST /api/sound/speak
{"text": "热点已开，客人可以连了", "tick": true, "speak": true, "rate": 0.95}
```

- `text`（必填）：最长 200 字，换行/制表符压成空格，控制字符直接丢掉，再按 `shellQuote` 拼命令。超长截断而不是报错。
- `tick`：是否先响一声「滴—哒」，缺省 `true`。
- `speak`：是否真的朗读，缺省 `true`。传 `false` 就是「只响一声」。
- `rate`：语速倍率，夹在 0.6~1.5，缺省 0.95。

返回 `{ok, via, text, voice, output}`。**`voice` 是关键**：只有 `via == "app"` 且要求朗读时才为 `true`，意思是「真的念出来了」。没装 App 时走的是 tinyplay 滴答或通知栏，文字念不出来，`voice` 就是 `false`，`output` 会直接说明。

面板的报时卡底部有输入框，「念出来」和「只响一声」两个按钮，回车也能播。

**给后续 TTS 留的位置**：`Speak()` 只负责清洗文字和选通道，真正的发音在 `play()` 的 App 分支里——现在是 `am broadcast` 交给系统的 `TextToSpeech`。要换成在线 TTS 或自建引擎，改这一段、把生成的音频用 tinyplay 播出去即可，`/api/sound/speak` 的协议不用动；`SpeechRequest` 里也留了 `rate`，加音色/语言只是多几个字段。

---

## 六点五、深度诊断（v1.10.0）

手机卡信息卡只回答「现在怎么样」，深度诊断回答「**为什么**」。面板上是一张折叠卡，点「展开」才去读，默认不拖慢任何东西；后端 `/api/phone/deep` 单独一个接口，结果缓存 15 秒，避免每点一次就跑十几个 dumpsys。

一共十五组，各自独立采集，某一组读不到只会在 `errors` 里留一条，不影响别的组：

| 组 | 命令 | 能解释什么 |
| --- | --- | --- |
| 发声通道 | `dumpsys audio` + `settings get global mode_ringer/zen_mode` | 报时听不见时，直接告诉你是音量 0、被静音，还是被勿扰拦了 |
| DNS | `dumpsys connectivity` + `settings get global private_dns_mode/specifier` | 私有 DNS（DoT）有没有偷偷接管解析；不生效时客户端会「能连不能上网」 |
| 路由与 MTU | `ip route show table all` + `ip -o -4 addr` + `ip link` | 默认出口是谁、网关、MTU 是否偏小、VPN 是否在链路上 |
| 应用流量 | `dumpsys netstats detail` | 本机哪个应用在吃流量（口径见下） |
| 后台限制 | `cmd netpolicy get restrict-background` + `settings get global low_power` | 省电模式/后台限制是否在压网络 |
| WiFi 中继链路 | `dumpsys wifi` 的 `mWifiInfo` | 上游 AP 的 BSSID、WiFi 代数、链路速率、信道 |
| 分区温度 | `dumpsys thermalservice` → 回落到 `/sys/class/thermal` | 是 SoC 热还是电池热，系统有没有开始节流 |
| 电池健康 | `dumpsys battery` + `cycle_count` | 健康度、材质、电压、库仑计、循环次数 |
| 小区与 5G | `dumpsys telephony.registry` | 小区 ID、PCI、TAC、EARFCN、频段、SS-RSRP/SS-SINR、NSA/SA |
| CPU 调频 | `cpufreq/*` 的 governor / cur / max / online | 核心是不是被压到最低频、有几个核在线 |
| 内存压力 | `/proc/meminfo` | 用 `MemAvailable` 算真实占用，而不是「总减空闲」 |
| 屏幕与电源 | `dumpsys power` + `dumpsys display` + 亮度 | 屏幕状态、刷新率、亮度、勿扰档位 |
| Root 与 SELinux | `magisk -v` / `ksud -V` / `apd -V` / `getenforce` | 到底是 Magisk、KernelSU 还是 APatch，SELinux 是 enforcing 还是 permissive |
| 系统与安全 | `getprop` 的指纹/补丁/BL 状态 | 系统指纹、安全补丁日期、BL 是否解锁 |
| 应用 | `pm list packages -3` + `dumpsys package com.hotspot.panel` | 三方应用数量，面板 App 装没装、targetSdk 多少 |

**流量的口径要说清楚**：`netstats` 统计的是**本机应用**的收发，自开机累计，不是实时速率；热点客户端走 NAT 转发的流量**根本不计入**（实测 `iface=wlan1` 在 netstats 里没有任何记录）。所以这张表能回答「是不是某个应用在偷跑占带宽」，回答不了「哪个客人用得多」——后者得走 conntrack，这一版没做。

### 这一版在真机上踩到的坑

深度诊断第一版在 mock 里全绿，装到一加 8T 上跑，几乎每一项都读错了。记在这里，免得下次重犯：

1. **5GHz 信道全错**：`freqToChannel` 写成 `(freq-5180)/5+1`，5180 MHz 算出信道 1（实际是 36），整个 5G 段偏了 35 个信道。这个 bug 在 v1.9.0 之前就一直影响着 WiFi 卡，只是没人注意。
2. **默认出口读不到**：安卓是分表路由，`ip route`（main 表）里根本没有 `default`，得 `ip route show table all`。
3. **接口列表全是噪声**：`ip link show` 里的 `sit0` / `ip6tnl0` / `bond0` / `rmnet_mhi0` 全被列了出来，还因为 `ip6_vti0` 的 MTU 1364 报了「MTU 偏小」的假警报。现在只显示有 IP 的接口，虚拟/隧道接口一律跳过。
4. **电池电压读成 0**：正则 `voltage:\s*(\d+)` 匹配到了前面的 `Max charging voltage: 0`，必须加行首锚点。
5. **SSID 丢失**：真机的 `mWifiInfo` 里 SSID **不带引号**（`SSID: lilikuaihuijia, BSSID: ...`），原来的正则要求有引号，于是一个字都没读到。
6. **分区温度为空**：这台机的 `dumpsys thermalservice` 里 `Cached temperatures:` 是空的、`HAL Ready: false`，得回落到 `/sys/class/thermal`。
7. **温度把电量当成了温度**：`/sys/class/thermal` 里混着 `pm8150b-bcl-lvl0=79` 这种电量档位，按温度显示就成了「79℃」。现在用和 `parse.go` 同一套 `reNonTempZone` 过滤。
8. **多卡属性带逗号**：`getprop gsm.network.type` 返回 `LTE,Unknown`，运营商是 `CHN-UNICOM,`，直接展示很难看，现在取第一段非空值。
9. **勿扰读错位置**：`settings get secure zen_mode` 是 `null`，真实值在 `global` 里。

### 温度为什么只剩十几行

`/sys/class/thermal` 在一加 8T 上摊开是 **64 个 zone**，而且同一颗传感器有三份采样：`cpu-1-2-usr`、`cpu-1-2-step`、`apc-1-max-step` 各自占一行，温度差 0.4℃。直接列出来，面板上要滚三屏，还看不出哪里热。

现在按词根归并成一组一行的「部件视角」，每组取该组最高温，并按重要性排序（CPU 0 → CPU 1 → CPU → GPU → 电池 → 充电 → 机身 → 射频 → 内存 → 摄像头 → NPU → 视频 → WiFi → SoC）：

| 分组 | 吸收的词根 |
| --- | --- |
| CPU 0 / CPU 1 | `cpu-0-*`、`cpu-1-*`、`cpuss-0-*`、`cpuss-1-*` |
| CPU | `apc-*`、其余 `cpu*` |
| GPU | `gpu*`、`gpuss-*` |
| 电池 | `batt*`、`bms`、`vbat*`、`pm8150b*` |
| 充电 | `charg*`、`chg*` |
| 机身 | `skin-*`、`shell*`、`quiet*`、`conn-therm`、`board*` |
| 射频 | `modem*`、`mmw*`、`rffe*`、`pa-*` |
| 内存 | `ddr*`、`pop-mem*` |
| 摄像头 / NPU / 视频 / WiFi | `camera*` / `npu*` / `video*` / `wlan*`、`wifi*` |
| SoC | 以上都不沾的（`aoss*`、`q6-hvx*`、`cmpss*`、`xo-*` 等） |

顺带把返回 0 的传感器丢掉——真机的 `pm8150l_tz` 一直是 0，留着只会让人以为有个 0℃ 的部件。一加 8T 实测从 64 行收到 **13 行**，最高温仍是 CPU 集群 38 度左右。

卡片那行的标签会标温度来源：`取自 sysfs` 表示这台机的 thermalservice 没缓存（走 `/sys/class/thermal`），`取自 thermalservice` 则相反。

### 性能：从 7.3 秒压到 2.2 秒

第一版整套跑完要 7.3 秒，面板上转半天。加了逐项计时（响应里的 `timing` 字段）才看清瓶颈：

- **温度兜底的 for 循环吃掉 4.5 秒**。写成 `for z in thermal_zone*; do cat $z/type; cat $z/temp; done`，四十多个 zone 就是八十多次 fork，在手机上每次 fork 几十毫秒。改成 `cat /sys/class/thermal/thermal_zone*/type` 一次读完（glob 由 shell 展开，cat 一次读多个文件），降到约 100ms。
- **每个 CPU 核心 3 次 exec**。8 核 24 次进程启动，改成 `cat cpu*/cpufreq/scaling_cur_freq` 一条读完，431ms → 70ms。
- **`dumpsys wifi` 全量要 1.4 秒**，只要 `mWifiInfo` 一行就够了，加 `grep -m1` 让 dumpsys 吃 SIGPIPE 提前退出，1391ms → 193ms。`dumpsys power`（1.4 秒）和 `dumpsys display` 同样处理。
- 六次 `getprop` 合成一次、六条 root 探测合成一次。

现在整套 2.0~2.9 秒，明细在面板底部「采集于 xx:xx:xx，耗时 xxx ms」和 `/api/phone/deep` 的 `timing` 里。想重新测一次，点「刷新」会带 `?force=1` 绕过缓存。

---

## 六点六、路由器策略（v1.11.0）

前面几版把「热点」这一层管得比较全了：能开能关、能踢人、能限速、能看客户端。但真按路由器后台的用法去用，还缺五件东西——**谁能上、谁和谁能互访、谁能被外网访问、DNS 归谁管、谁在偷跑流量**。这一版补齐这五件，全部落在 iptables 上（没有 root 时前端会标「计数链未安装」，不会假装生效）。

### 为什么安卓热点能用 iptables 管

安卓的 SoftAP 是**路由式转发**，不是桥接：客户端拿到的 `192.168.43.x` 由手机分配，手机自己是 `192.168.43.1`，客户端之间互访、客户端出网都要经过内核的 `FORWARD` 链。所以在这里挂规则是**真的生效**，而不是像某些桥接 AP 那样只能靠驱动层的客户端隔离。

面板建了四条自定义链，各自职责单一：

| 链 | 挂点 | 作用 |
| --- | --- | --- |
| `HSP_CNT` | `FORWARD` 第 1 条 | 按客户端 IP 双向计数，目标 `RETURN` 只记账、不改转发结果 |
| `HSP_ACL` | `FORWARD` 第 2 条 | 黑名单按 MAC `DROP`；白名单按 MAC `RETURN`，末尾对整接口 `DROP` |
| `HSP_ISO` | `FORWARD` 第 3 条 | `-i wlan1 -o wlan1 -j DROP`，客户机之间互相看不见 |
| `HSP_FWD` | `nat` 表 `PREROUTING` | DNS 劫持（`-p udp --dport 53` 改写到指定服务器）+ 端口转发 `DNAT` |

挂载顺序是 `CNT@1 → ACL@2 → ISO@3`：先计数（无论最终放行还是拦截都要算到人头上），再判黑白名单，最后拦内网互访。每次改动都是「先按序号删 1~5 次再按新配置建」，所以重复下发不会堆规则。

### 五块功能

**客户端隔离**：一个开关。开了以后连着热点的设备互相 ping 不通、也传不了文件，但都能正常上网。适合把热点给客人用。

**白 / 黑名单**：三档 `off / black / white`。黑名单是逐 MAC `DROP`；白名单是逐 MAC `RETURN`，链末尾对整接口 `DROP`——所以白名单一旦打开，**名单外的人立刻断网**。为了避免「一点白名单把自家设备全踢了」，面板切白名单时会弹确认框，并把当前在线设备的 MAC 自动塞进去（也可以点「放行当前全部」补录）。名单按 MAC 存，客户端换 IP 也不影响。

**端口转发**：把手机对外暴露的端口转到某个内网客户端，比如 `8080 → 192.168.43.100:80`，用手机当跳板访问客户机上的服务。最多 16 条，端口 + 协议（tcp/udp/both）做唯一键，同端口同协议重复添加会被拒（409）。内网端口留空则等于外网端口。

**DNS 策略**：打开后把客户端发往 53 端口（UDP/TCP）的查询在 `nat/PREROUTING` 上 `DNAT` 到指定的 DNS（默认 `223.5.5.5`）。客户端里写死的 `114.114.114.114` 也会被改写——这是让「能连不能上网」的客人一键恢复上网的最快办法。

**定时断网**：按设备配时段（`22:00→07:00` 表示跨零点，`days` 指开始那天），到点自动把设备挡在热点外，过点自动放开。走自建链 `HSP_SCH`，最多 8 条。关键点是**不在时段里就完全不建规则**——`build()` 每轮只比一次字符串，集合变了才重建 iptables，所以平时零开销。

**今日流量账**：按客户端 IP 双向计数，跨零点只清今日保留累计。面板上按今日总量倒序显示前 8 台，设备行里也能直接看到「今日 ↓x ↑y」。

### 流量账的几个坑（都写在代码里了）

1. **必须 `iptables -L -x`**：不带 `-x` 时 iptables 会把 `98765432` 显示成 `98M`，精度直接丢掉，累计几十 GB 后会失真到没法看。
2. **规则要一次下发**：8 台设备就是 16 条规则，逐条 `exec` 会 fork 16 次，在手机上每次 20~40ms，一轮轮询直接把面板拖慢。现在全部拼成一条 shell 一次执行。
3. **重建后第一轮只记基线**：规则刚建时计数器从 0 开始，如果直接拿「当前计数 - 上次计数」会得到 0 或负值。所以重建后打 `baseline` 标记，下一次采样只记基线不累加。
4. **注释就是索引**：每条规则带 `-m comment --comment "u:aa:bb:cc:dd:ee:ff"`，解析时从行尾注释取 key。比按行号顺序对应稳，重建规则也不会串。
5. **签名没变就不碰 iptables**：指纹是「接口 + 排序后的 `mac=ip` 串」，顺序无关。只要客户端集合没变，每轮轮询只跑一条 `iptables -L` 读计数。

### v1.11.2：流量「永远是 0」的真正原因

真机上出现过一次很难看的现象：`traffic.json` 里 3 台设备明明在列，`up_today` / `down_today` 却恒为 0，面板的 `traffic.error` 还是空字符串——等于所有证据都指向「一切正常，就是没流量」。

逐层排下来是三个独立的毛病叠在一起：

1. **一个布尔位锁死了整条链路**。`Sample()` 开头是 `if !installed { return }`，而 `installed` 只在重建成功时置 true。只要有任意一轮重建因为瞬时状态失败（热点接口一时读空、某条命令退出码非零），`installed` 就被置 false；又因为 `Apply()` 已经把这个签名记进 `t.sig`，后续每轮都走 `sig == t.sig` 提前 return——**再也没人把 `installed` 置回来**。于是采样永久停摆，而 `readErr` 保持空。现在 `Sample()` 不再用 `installed` 当闸门：每轮老老实实读一次计数链（约 30ms），能不能读通由结果决定，不由标志位决定。
2. **失败被 `2>/dev/null` 吞成了静默**。重建命令大量带 `2>/dev/null`，失败时既没有 stdout 也没有 stderr，`firstLine("")` 返回「无输出」四个字，面板上就是一句没有信息量的红字。现在统一走 `cmdResult.Fail()`：没输出就带退出码（`命令执行失败（退出码 2）`），超时说超时。
3. **空操作被当成失败**。`for i in 1 2 3; do iptables -D ... || break; done` 在「本来就没有规则可删」时，`-D` 失败就 `break`，整个 `for` 的退出码非零——清理动作反而报错，`backend.error` 里常年挂着一句「无输出」。现在这类清理段统一补 `; true`，并且**每轮采集先清空 `backend.error`**，让它描述「此刻」而不是一条历史记录。

顺带修的两处：

- **条目在首轮就建出来**。原来 `if delta == 0 { continue }` 在 `t.item(mac)` 之前，规则刚挂上、流量还没来时压根不建条目，面板上那台设备像从没连过。现在先建条目再判断增量。
- **`/api/router` 不带诊断信息**。它不触发采集（只有 `/api/state` 才跑 `build()`），所以对着它看流量永远是初始值。现在流量的 `Snapshot` 里带一个 `dbg`：最近一轮重建的客户端数 `n`、退出码 `code`、错误首行 `text`，以及采样读到的字节数 `bytes`、解析出的 key 数 `keys`。真机上一眼就能分清「没采集」还是「采集了但计数是 0」：

```
version=1.11.2  installed=True  err=[]
dbg: n=3 code=0 bytes=851 keys=6 text=ok
```

真机闭环验证（一加 8T + APatch）：挂一条探针规则 `u:de:ad:be:ef:00:01` 指向电脑 `192.168.0.100`，`ping -c 20 -s 1200` 之后面板读到 `up_today=27814`；同时真实客户端 `36:e5:c5:59:b6:7f` 的下行也记到 `34129`。验证完探针已清理。

**口径限制**：计数只覆盖 IPv4。安卓 11 的 SoftAP 会给客户端下发 IPv6 地址，白黑名单与隔离在 v6 链路上目前是漏的（`ip6tables` 没挂）。要严格管控就把热点的 IPv6 关掉，或等后续版本补 `ip6tables`。

### v1.11.3：三个「面板上点了没反应」的语义漏洞

真机复验路由策略时抓到的，都不是崩溃，而是**看起来成功、实际没生效**：

1. **新加的定时断网默认是关的**。`normalizeSchedule` 把 `enabled` 原样透传，API 没传就是 `false`，用户加完一条 22:00–23:00 的规则，`HSP_SCH` 里一条规则都没有。现在新增时段强制 `enabled=true`，开关走单独的 toggle。
2. **黑名单模式下「拒绝」被当成了「移出白名单」**。`SetAllowed(mac,false)` 不管什么模式都只动 `Allowed` 列表，而黑名单看的是 `blocked`，于是真机上点完拉黑，`HSP_ACL` 是空链。现在 black 模式里 `allowed=false` 直接落到 `cfg.Blocked`，`allowed=true` 即解封。
3. **`acl_mode=off` 时封禁链根本不挂**。原来只在 `mode != off` 时挂 `HSP_ACL`，用户在「关闭」状态下封一台设备，实际只有 v1.2 时代的老链 `HOTSPOT_BLOCK` 在拦，`HSP_ACL` 空着——两条链各管一半，排查起来很费劲。现在只要 `blocked` 非空就挂链，封禁只认一处。

4. **老链 `HOTSPOT_BLOCK` 退场**。v1.2 时代的封禁链一直挂在 `FORWARD` 第 2 位，和 `HSP_ACL` 同时存在，同一份 `blocked` 名单被下发两遍，谁先命中谁生效——排查时看着像「规则只下发了一半」。真机上点一次拉黑，`HSP_ACL` 明明有 DROP 规则，接口却返回 409，就是老链那 30 行在报错。现在封禁只走 `HSP_ACL`，`applyRouterPolicy` 每轮顺手把旧机器的 `HOTSPOT_BLOCK` 挂载摘掉，`applyBlockRules` 整段删除。

顺带把「下发失败」的错误描述统一成带退出码的文本，`backend.error` 每轮采集前清空，不再挂着历史红字。

#
## v1.19.0 · 自动场景与省电

热点自动开关，判断逻辑是"投票 + 优先级"，面板上把每张选票都列出来，为什么开/关一眼可见，不用猜。

| 优先级 | 来源 | 说明 |
|---|---|---|
| 4 | 定时规则 | 支持按星期、跨零点（周五 22:00→周六 02:00 按开始那天算） |
| 3 | 定位围栏 | 半径 5–5000 米，带回差防抖；定位过期（默认 10 分钟）就不动作 |
| 2 | WiFi 触发 | 连上指定 SSID 就开，室内比定位可靠 |
| 1 | 出门兜底 | 配了「开」时段但当前都不匹配 → 关 |
| — | 手动冷却 | 面板上手动开关后 15 分钟内场景不抢控制权 |

### 定位为什么不能直接用 dumpsys

Android 11 没有 shell 取"当前定位"的接口，只能读 `dumpsys location` 里各 provider 的
`last location` 缓存，每条自带 `et=+2d4h57m50s` 这样的 elapsed 时间戳。选点规则因此是
**先比新旧、再比精度**：一开始按"gps 优先"打分，结果一块一天前的 GPS 缓存压过了 30 分钟前
的 network 定位，围栏会把人判到几公里外。现在按分钟计龄（最多差 500 分），新鲜度压倒精度。

坐标有三条来源，取最新那条：系统缓存、App 上报（`POST /api/scene/loc`）、手机浏览器
`navigator.geolocation`。手机定位总开关关着时，`AutoEnable` 会顺手 `cmd location set-location-enabled true`。

### 开机规则怎么判断"开机"

不看进程活多久，看设备 uptime（`/proc/uptime`）。但只有"进程启动时刻离开机时刻不到 3 分钟"
才认为这次是开机自启——否则你中午手动重启一次面板，uptime 早过了 25 秒，热点会被直接顶开，
而你刚关掉它。判成不是开机自启就整轮跳过，绝不事后补开。

### 省电为什么只压 max_freq

不切 governor 到 powersave：powersave 把频率钉在最低，热点转发在网络中断上下文里跑，
钉死后延迟飙升、客户端直接卡。所以只写 `scaling_max_freq`，给每簇一个天花板，调频照旧交给
schedutil。写之前把原始值存 `cpu_baseline.json`，面板一键还原，进程退出也还原。

实测这台一加 8T 是三簇：`policy0` 核 0-3（1.80G）/`policy4` 核 4-6（2.42G）/`policy7` 核 7（2.84G），
档位对应 100% / 88% / 62% / 42%，写入时按 `scaling_available_frequencies` 挑不超过上限的最大值。

### 耗电诊断

读 `dumpsys batterystats` 的 `Estimated power use (mAh)` 段，配 `pm list packages -U` 把 uid 映射成包名，
输出"谁在耗电 + 一句人话结论"。真机实测数据：

- 系统估算 1454 mAh，电池实测放出 6120–6570 mAh（容量 4500）
- **Uid 0（root/热点转发）865 mAh**：cpu=210 wake=65.9 radio=255 wifi=334 —— 热点本身的开销
- 屏幕 111 mAh、待机 78.2 mAh
- **息屏放电 135 mAh vs 亮屏 15 mAh**，9 倍差距指向待机漏电

### 新增接口

| 接口 | 说明 |
|---|---|
| `GET/POST /api/scene` | 读/存全部场景配置 |
| `POST /api/scene/rule` | 单条规则增删改（`enabled` 用指针，没传默认启用） |
| `GET/POST /api/scene/loc` | 读/上报坐标，`use_as_center` 可直接设为围栏中心 |
| `POST /api/scene/run` | 立刻跑一轮判断，`force` 忽略手动冷却 |
| `GET/POST /api/power` | 省电配置 |
| `POST /api/power/profile` | 立即切档 |
| `POST /api/power/restore` | 还原频率基线 |
| `GET /api/power/drain` | 耗电诊断（`?force=1` 跳过缓存） |

前端两个新卡片：`自动场景 · 定时 / 定位 / WiFi`（顶部一条结论条 + 选票列表 + 动作日志）、
`省电与耗电诊断`（分区频率上限、耗电条形图、结论）。

## v1.19.44：通知扇出、配额、手机曲线、上游告警、Token、备份、自更新

这一版的主题是"补上缺口"，八件事：

| 能力 | 接口 | 说明 |
| --- | --- | --- |
| 通知扇出 | — | 接入/离开统一走 `pushNotice`，所有已启用的通道都会收到；通道为空才回退系统通知 |
| 设备离开 | `POST /api/router/notify {"notify_leave":true}` | 以前只在接入时通知，人走了不知道 |
| 日志轮转 | — | 超过 2 MB 就 `hotspotd.log` → `hotspotd.log.1`，检索两份都读 |
| 流量配额 | `POST /api/router/quota {"action":"set","mac","daily_mb":1024,"act":"throttle"}` | `act` 三选一 throttle / block / kick；同设备同日只触发一次 |
| 手机曲线 | `GET /api/phone/history?minutes=720` | 分钟桶，截面返回 `points` + `min_level` / `max_temp` / `min_rsrp` |
| 上游守护 | `GET/POST /api/upstream` | `{"enabled":true,"target":"223.5.5.5","interval":60,"fails":3,"speak":true,"notify":true}`，`probe:true` 立即探一次 |
| DHCP 租约 | `GET /api/router/leases` | 读 `/data/misc/dhcp/dnsmasq.leases`；netd 内部 DHCP 的 ROM 读不到会回 `error` |
| 最大连接数 | `POST /api/router/notify {"max_clients":4,"kick_idle":true}` | 超员踢 `InactiveMS` 最大的那台，30 秒内不重复踢 |
| 自更新 | `GET/POST /api/update` | `{"action":"set|download|apply","url","sha256"}`；下载到 `hotspotd.new`，覆盖前留 `.bak` |
| API Token | `GET/POST /api/api-token` | `{"action":"set|generate|clear"}`；之后 `Authorization: Bearer <token>` 可调任意 `/api` |
| 整包备份 | `GET /api/backup/export` / `POST /api/backup/import` | 收 config / traffic / events / phone_hist / screen_quality；导入只认白名单文件名 |
| 投屏手势 | `POST /api/screen/gesture {"kind":"longpress|doubletap","x","y"}` | 长按 = 原地 swipe 停留 700ms；双击 = 90ms 内两次 tap |
| 存当前帧 | `POST /api/screen/save` / `GET /api/screen/shots` | 落 `shots/`，只留最近 30 张 |

几个实现上的取舍：

- **配额只算"经过热点的流量"**，手机自己刷视频不算。真要管手机自己，得走系统的 `NetworkPolicyManager`，那是另一套权限，不在这个面板的范围里。
- **上游判"通不通"用 ping 目标地址**，不看手机自己的网络状态——因为最有价值的场景恰恰是"手机自己能上网、但转给客户端的那条链路断了"（中继掉到别的 SSID、上游路由抽风）。
- **Token 一开，cookie 和 Bearer 两条路都能走**，不会把你现存的面板登录踢掉；关掉就恢复只认 cookie。
- **备份还原不自动重启**，因为手动 `setsid` 起来的进程没有人守，`os.Exit(0)` 之后就没了。要用新配置得自己重启一次。

## v1.19.43：画质档位、流量曲线、日志检索、配置搬家

四个接口都是"补一个能解释具体故障的能力"，不是凑数：

| 接口 | 说明 |
|---|---|
| `GET/POST /api/screen/quality` | 截图档位 `high`(720 宽,q80) / `medium`(540,q72) / `low`(360,q62)，落盘到 `screen_quality.json` |
| `GET /api/router/history?minutes=180` | 分钟桶 `{t, up, down, n}`，保留 24 小时；`points` 里带未结算的当前分钟 |
| `GET /api/log?q=&level=&lines=` | `level` 支持 `err` / `warn` / `speak`；返回 `matched` / `scanned` / `trimmed` |
| `GET /api/config/export`、`POST /api/config/import` | 导出整份配置；导入是**合并**语义，只接受白名单键，`path` 之类内部字段会被忽略并列在 `skipped` 里 |

关于合并导入：实现上没有"新建 Config 再整体替换"，因为 `Config` 里带着 `sync.Mutex`（整体赋值过不了 `go vet` 的 copylocks）和 `path`/`rev`（`rev` 归零会让面板把缓存当成过期）。走的是"当前配置 marshal 成 map → 覆盖请求里出现的键 → unmarshal 回原对象"，这样未提及的字段原样保留，`path` 和 `rev` 也不动。

关于分钟桶：`histMin` 是当前桶的分钟起点，`FlushMinute` 只在下一次采样的时刻跨过分钟边界时落点。手机休眠导致采样中断时只会少几个点，不会出现"时长对不上"的错位——图表横轴按绝对时间戳铺，缺的地方自然留空。

## v1.18.0：不再丢帧（丢一帧就定住），加画质档

真机上量到的事实：手机屏幕 120Hz，`screenrecord` 就按 120fps 出帧，一个 3 秒窗口能出 350+ 帧，服务端时间轴也是准的（`dt 合计 3.00s / 墙钟 3.00s`）。所以「卡」不在编码，在消费端。

这一版改了三处：

- **服务端不再丢单帧**。原来某一路观众读得慢、缓冲满了就 `default:` 扔掉这一帧——H.264 的 P 帧依赖前帧，扔一个之后 MSE 整段拒收，画面就永久定在那一帧上。现在缓冲满直接把这一路断开，前端重连后重新拿关键帧，最坏是闪一下，不会僵住。
- **前端定时泵 + 更大攒批**。append 只靠 `updateend` 驱动，一旦某次 append 迟迟不结束队列就堆着没人推；现在 25ms 兜底泵一次，每次攒 32 个 box 再 append。落后 0.8 秒就贴回画面前沿，监控要的是「现在」不是补播。
- **画质档**。解码跟不上/热点上行紧张时，面板上可以直接把画质压到 324x720 / 2Mbps，服务端会重启编码器，前端自动重连吃新尺寸。

### v1.17.7：修「画面定住」，并把分辨率降到 432x960

加诊断日志之后真相清楚了：服务端时间轴是准的（`dt 合计 3.03s / 墙钟 3.01s`，363 帧 / 3 秒 = 120fps，编码器就是按 120Hz 屏幕满帧在出）。卡的是前端——队列超过 300 个片段就 `shift()` 砍掉最老的，而 H.264 的 P 帧依赖前帧，中间缺一个，MSE 就会整段拒绝 append，`buffered` 不再前进，画面看着就是定住。

两处改动：

- 前端不再丢中间帧。积压超过 600 个片段说明本机解码真的跟不上，此时清空队列并重连，重新拿一个 IDR 从头开始——画面闪一下，但不会僵在旧帧上。
- 长边 1200 → 960（432x960），码率 6M → 4.5M。120fps 下像素数降了 36%，解码压力跟着降。

### v1.17.5：前端攒批 append，解决「画面跟不上」

时间轴修好后，真机浏览器里仍只能跑到实时的 30%，`currentTime` 一直贴着 `buffered.end`，看起来就是卡。原因不在编码也不在网络：手机在 90~120fps 出帧，每帧一个 `moof+mdat`，前端逐帧 `appendBuffer`，`SourceBuffer` 就一直在 `updating`，播放端只能排队干等。

改成每次攒 16 个 box（约 8 个片段、80ms 画面）拼成一次 `appendBuffer`，追加次数从每秒一百多次降到十几次。同时把追帧阈值从 0.8s 放宽到 1.2s，避免正常抖动也触发 seek。

### v1.17.4：时间戳改用「数据到达时刻」

v1.17.3 把帧时长按批均摊后，真机复测时间轴仍只有真实速度的 30%。抓 10 秒码流解出来：714 个 fragment 加起来只有 6.6 秒，帧长中位数 741 ticks（8.2ms），大量顶着 555 的下限。

根因是时间戳取的是 channel **出队**时刻。读 goroutine 会提前往缓冲里塞好几批数据，出队间隔反映的是本进程处理速度，而不是画面真实推进速度，于是每批被算得比实际短。改成在 `Read` 返回那一刻就打上时间戳（`videoChunk{data, at}`），一路带到分片器。

`### v1.17.3：修时间轴快放 + 补 High profile 的 avcC 字段`

真机上把面板塞进一台无头浏览器实跑，量出来的问题：

- **画面快放 1.5 倍**。5.05 秒的真实时间，视频时间轴只走了 3.3 秒，`currentTime` 追着 `buffered.end` 跑，动作明显加速。根因是时间戳按"距上一帧的到达间隔"给：管道一次 `Read`（64KB 起）会带回好几帧，只有第一帧能拿到真实间隔，后面每帧都撞上 1ms 下限，整批被压扁。改成"本批到达间隔 ÷ 本批帧数"均摊，并把单帧时长钳在 6ms~50ms。
- **`avcC` 缺色度和位深**。ISO 14496-15 规定 profile 为 100/110/122/144（High 系列）时，`avcC` 尾部必须再跟 chroma_format / bit_depth_luma / bit_depth_chroma / SPS-ext 四个字节。一加 8T 的 `screenrecord` 吐的正是 `avc1.64002A`（High 4.2），之前这段是缺的，严格的解析器会拒。补齐后 ffprobe 读出 `profile=High`，新增 `TestMP4HighProfileExt` 闭环验证。
- **心跳不再计入帧率**。静止时补的重复帧会拉高 `fps`，现在单独统计，面板上的帧率是真实编码帧率。

无头浏览器实测（540x1200 / H.264 High 4.2 / 软解）：滞后稳定在 0.2~0.35 秒，丢帧 2.6%，`readyState=4` 持续播放，点击坐标按 `object-fit:contain` 换算后落点正确。

### v1.17.0：投屏换成 H.264 硬编（真 30fps）+ 点击坐标修正

上一版的实时画面是 `screencap -p` 循环截图，真机上量到 **760ms 一帧**——PNG 的 zlib 压缩全压在 CPU 上，所以最理想的 2fps 都跑不满，实际是 1fps 出头的幻灯片，点完屏幕要等一秒多才看到反应，用起来像"不能点"。

这一版换成 scrcpy 那套思路：让系统的 MediaCodec 硬编 H.264，服务端只做封装。

**1）抓流：`screenrecord --output-format=h264 -`。**
实测同一台机器：`screencap -p` 760ms/帧，`screencap`（raw）120ms/帧，而 screenrecord 直出裸码流基本不吃 CPU。分辨率按 `wm size` 的一半走（一加 8T 1080x2400 → 540x1200），4Mbps。

**2）封装：自写 annex-b → fMP4。**
浏览器不认裸 H.264，MSE 只吃 mp4/ts 容器。所以服务端把码流切成 NAL，再套 `ftyp + moov + (moof + mdat)*` 的分片 mp4。

两个容易写错、写错就整条流报废的点：

- **sample 不是 annex-b**。`avcC` 里写了 `lengthSizeMinusOne=3`，意味着 mdat 里每个 NAL 前面必须有 4 字节长度前缀。最初直接塞裸 NAL，ffmpeg 把 NAL 头 `0x65` 当成长度高字节读，报 `Invalid NAL unit size (1703445515 > 4172)`。
- **`trun` 的 flags 是 0x000701**，不是 0xF01。多写一位 0x800（composition time offset）但没真写这个字段，解析器就会整体错位。

验证方式是不依赖真机：单元测试用 ffmpeg 现场生成一段 H.264，走自己的封装器，再用 `ffprobe -count_frames` 验回来必须认出 `codec_name=h264`、尺寸对、帧数对得上。CI 环境自带 ffmpeg，本地没有就跳过。

**3）screenrecord 180 秒上限。**
到点进程自己退出，循环重起。重起后码流时间戳会归零，所以 muxer 实例复用、`baseTime` 接着往下走，浏览器侧时间轴是连续的，不用处理 discontinuity。实测重启点不会有黑屏。

**4）静止画面不出帧。**
编码器只在画面变化时吐数据，实测静止 5 秒只有 208 字节。不补的话 MSE 缓冲耗尽就定住。所以 700ms 没新帧就用同一份 NAL 重封一帧发出去，内容不变、只推进时间轴。

**5）HTTP 分块会把 segment 切两半。**
`appendBuffer` 只吃完整 box，边界错一次就报错停流。前端加了个按 box 长度重新对齐的拆包器（读 size + type，不够长就等下一块），并且把 `ftyp` 和 `moov` 拼成一个 init segment 再交给 `addSourceBuffer`——单独 append 一个 ftyp 会被忽略。

**6）点击坐标。**
`<video>` 是 `object-fit: contain`，比例不符时会有黑边，直接按 rect 换算会偏。改成先算实际画面区域（`min(rect.w/vw, rect.h/vh)` 缩放后的居中矩形），再映射到手机物理坐标。顺带点完给 160ms 边框闪一下，不用等下一帧回来才知道点到了。

**7）降级。**
`MediaSource` 不支持或编码器起不来（没 root、设备禁了 screenrecord）时自动退回 MJPEG，面板上也能手动选模式。mock 环境下接口 800ms 内就明确返回错误，不会让前端干等。

**8）真机上撞到的三个坑（v1.17.1）**：

- **熄屏时启动，永远不出帧**。进程活着、`frames` 恒为 0，重启进程才恢复。所以录制前先 `dumpsys power` 看 `mWakefulness`，不是 `Awake` 就 `input keyevent 224` 唤醒并过锁屏。副作用是点「实时画面」会顺带点亮手机，面板上会提示一句。
- **只 Kill 不 Wait，攒僵尸**。真机上测到 4 个 `Z` 状态的 `screenrecord` 挂在面板进程下。`ctx` 取消那条路径只 `cmd.Process.Kill()` 没 `cmd.Wait()`，加了 `sync.Once` 包一层，两条退出路径都回收。
- **60fps 时时间轴被写快**。Android 11 的 `screenrecord` 没有 `--max-fps`，它跟着屏幕刷新率出帧，120Hz 机器实测 54fps（18ms/帧）。每帧时长原来有 10ms 下限，于是 54fps 的码流被写成 100fps，播放起来是快放。下限改成 1ms，同时码率从 4Mbps 提到 6Mbps（分辨率不变，帧率翻倍后 4Mbps 会糊）。
- **开机自启时背光节点探测失败**。那时屏幕还 Dozing，sysfs 读不出来，`node` 一直是空，面板显示「节点：未找到」，黑屏按钮也用不了。改成亮屏且节点为空时补探一次（10 秒一次，不刷屏）。

实测数据（一加 8T / APatch / Android 11）：`screencap -p` 760ms/帧 → `screenrecord` 出帧间隔 33ms，抓 3 秒得 61 个 `moof`（约 20fps，屏幕静止时靠心跳补帧），box 结构 17294 字节一个不差；黑屏模式下视频照常输出（3 秒 35KB），点击 `540,30` 前后两帧 md5 不同，说明点击真的落到屏幕上。

### v1.16.1：两个真机 Bug（APN 编码、背光节点）+ 切换前备份 + 多值字段保真

这两个都是 v1.15.0 装上真机后才暴露的，本地 e2e 和单测都测不出来，因为它们依赖真机的 ROM 数据与 SELinux 域。

**1）正在用的 APN 不出现在列表里，而且所有条目 `current` 都是 false。**

现场：一加 8T，三张卡。`/api/phone/apn` 只剩 6 条（v1.13.0 已把 4000+ 条的整表直出压掉了），但当前生效的 `_id=4058 5gnet-pro` 不在里面。

根因在编码拼接：`siminfo` 给的 `mnc` 是去掉前导零的（联通 460/06 存成 `6`、460/01 存成 `1`），拼出来是 4 位的 `4606`；而 `telephony/carriers` 表里的 `numeric` 是 5 位的 `46006`。两边永远对不上，那行 APN 就被当「别的运营商的模板」过滤掉了。

修法是加 `normPLMN`：MCC 3 位 + MNC 补到 2 位，读 siminfo 和读 carriers 两侧都过一遍再比较。现在 4058 正确返回并标成 `current`。

**2）黑屏功能整个不可用：`node=""`、`max_brightness=0`。**

现场：`/sys/class/backlight/panel0-backlight` 明明存在，`su -c cat` 能读到 `brightness=0` / `max_brightness=2047`，但面板接口报没有节点。

根因是权限面不一致：`pickNode` 用进程内 `os.Stat` / `os.ReadFile` 探测 sysfs，而 `hotspotd` 跑在 `u:r:magisk:s0` 域，SELinux enforcing 下直接读会被拒（`readIntFile` 拿不到值就返回 0，和「文件不存在」长得一模一样）。面板其它命令都走 `su`，只有背光这一块漏了。

修法：`pickNode` 改成一条 shell 探测（`for d in ...; do cat max_brightness; done`），`readIntFile` / `writeIntFile` 保留进程内快路径、失败后自动退回 shell。现在能正确选到 `panel0-backlight`，max=2047。真机验证：黑屏时 `brightness=0` 而 `display_state=ON`，`screencap` 抓到的仍是完整画面（960KB、平均亮度 27.8/255），退出后息屏超时还原成 30000。

**3）APN 切换会把 preferapn 那一行的原内容冲掉。**

这是 `switchAPN` 的设计代价：真机上唯一生效的路径就是把目标 APN 的字段抄进 `current=1` 那一行（改 id 或调 `setPreferredApn` 都会被系统静默丢弃）。问题在于用户自建的 APN（比如这条 `5gnet-pro`）在 carriers 表里往往只有这一行，切走之后就再也找不回来。

现在第一次切换前会把该行整行快照存进 `config.json` 的 `apn_original`（apn/name/type/user/password/proxy/port/server/protocol/sub_id），面板上多一个「还原原始 APN」，接口是 `POST /api/phone/apn/restore`。`GET /api/phone/apn` 也带上 `original` 字段，前端据此显示「已备份：xxx · 时间」。

**4）`type` 被截断成 `default`（真机上还原后才看出来）。**

`content query` 的行是 `_id=4058, name=5gnet-pro, type=default,supl` 这种逗号分隔文本，按字段正则切只能拿到 `type=default`，后面的 `supl` 被吃掉了。切过去/还原回来之后，APN 的 `supl` 就丢了（AGPS 辅助定位会受影响）。

修法：加 `readAPNFieldRaw(id, field)`，用单字段投影（`--projection type`）查一次——这时整行只有一个 `k=v`，逗号全属于值。`queryAPNRow` 里对 `type` 用它补一遍。

### v1.15.0：智慧充电

手机厂商那套「智能充电/优化充电」的根逻辑：**电池最怕的不是充电次数，而是长时间挂在 100% 满电高压状态**。所以夜里先充到目标电量就停着，快到设定的出门时间再放行充满。

- 保护时段（默认 `23:00~07:00`，跨天可配；`from` 与 `to` 填成一样表示全天生效）
- 时段内到 `target`（默认 80%）就停，掉到 `target - hysteresis`（默认 5%）才回充
- 距离 `to` 只剩 `fill_lead_min`（默认 60）分钟时放行充满
- 温度联动：电池到 `cool_down_c`（默认 0 = 关闭）时目标再自动降 5 个点，且不低于 50%

三个控制器（电量、温度、智慧充电）共用同一个停充开关，仲裁规则统一为：**任一方要求停就停，恢复必须全部松口**。三边的触发原因会合成一句通知，温度排最前（硬约束）。

接口：`POST /api/phone/smart`；状态在 `GET /api/phone` 的 `charge.smart_charge` 里，含 `effective`（温度联动后的实际目标）和 `in_window`（是否在保护时段内）。

### v1.14.0：充电温控

电池温度过高时停充，降下来再恢复，带自己的冷却窗口。和「充电保护（按电量）」共用同一个停充开关，所以不能两个控制器各写各的——必须在 `applyChargeGuard` 里先把两边的意愿算出来，再合成一次实际动作：

- **停**：任一方要求停就停（电量到上限 **或** 温度超上限）
- **恢复**：必须两边都松口
- 两边的冷却计时**各自独立**。共用一个计时会出现「因为刚按电量恢复过，所以温度 45℃ 也不许停」这种事故

默认 40℃ 停充 / 36℃ 恢复 / 最短间隔 5 分钟，可调范围：停充 30~70℃、恢复 20~（停充-1）℃、间隔 1~180 分钟。通知文案会把触发方说清楚，两边同时触发时合成一句（温度排前面，因为温度是硬约束）。

接口：`POST /api/phone/tempguard`（`enabled` / `stop_at` / `resume_at` / `min_interval_min`）；状态在 `GET /api/phone` 的 `charge.temp_guard` 里，另有 `level_hold` / `temp_hold` 两个字段说明当前是谁在拦着。

### v1.13.0：多渠道推送 + 充电插拔通知 + APN 列表修复

通知原来只有一条出口（手机通知栏）。这版把它拆成「通道列表」，一条事件可以同时投到多条通道，任意一条通了就不算丢：

| 类型 | 要填 | 说明 |
|------|------|------|
| `system` | 无 | 走 root 的 `cmd notification`，锁屏也能看到 |
| `ntfy` | 主题（可选令牌） | 服务器留空即 ntfy.sh；走 JSON publish，中文标题不乱码 |
| `bark` | 设备 key | 点对点推 iPhone |
| `serverchan` | SendKey | 推到微信 |
| `telegram` | bot token + chat_id | |
| `wecom` | webhook 地址 | 企业微信群机器人 |
| `webhook` | 地址（可选令牌） | 任意接收端，令牌以 Bearer 放进 Authorization |

接口：`GET/POST /api/notify/channels`、`POST /api/notify/test`（返回**逐条**结果，哪条通、哪条为什么没通都显示在面板上）。最多 8 条通道，`system` 只留一条，非法类型直接丢弃；全丢光时自动回退一条 `system`，保证通知链路永远有出口。

新增两类事件通知，都带当时电量：

- **插上电源**：`开始充电，当前电量 N%`
- **拔掉电源**：`停止充电，当前电量 N%`
- 另外充电保护主动动手时也推一条：`充电保护：已停充 / 已恢复充电`

插拔靠 `PhoneBattery.Plugged` 的前后变化判断，进程刚启动时只记基准不补发。充电保护停充不会改变 `Plugged`，所以这两件事不会混成一条。

**APN 列表从 4000+ 条回到几十条**。根因是 `content query --where numeric=46006` 在部分 ROM 的 telephony provider 上被直接忽略，把整张 carriers 模板表（全运营商共享，一加 8T 上 4000+ 行）原样吐回来。改成一次查全表、在 Go 侧按「`sub_id` 指向本机已知卡 + 运营商编码对得上」筛，再按「编码+接点+类型+名字」去重，`current=1` 的那条优先作为代表。真实 APN 也被写成 `sub_id=-1` 的 ROM 会退回只按编码挑，靠去重压回合理数量。

### v1.12.0：手机画面投屏 + 「黑屏但画面照常」

面板里加了一张卡，直接把手机屏幕画出来，点画面就等于点手机。核心难点不是截屏，是**不想让手机亮着**：

- **截屏**：`screencap -p` 直接出 PNG，原样转发。1080×2400 一帧通常 300–800KB，2fps 在局域网里不挤。没有走「RGBA → Go 里编 JPEG」，那要多解一次 PNG，每帧多几十毫秒，不划算。
- **连续流**：`GET /api/screen/stream` 用 `multipart/x-mixed-replace`，浏览器 `<img>` 原生支持，面板不用写解码。抓帧只有一个 goroutine，没人看的时候直接不抓，多开浏览器不会 N 倍 CPU。
- **黑屏保画面**：不是关屏，是**只把背光写 0**。`Display Power` 仍是 ON，SurfaceFlinger 照常合成，`screencap` 拿到真实画面，人眼看是黑的。三个真机坑：
  1. `Display Power` 一旦是 OFF，截出来全是黑图——进黑屏前必须先 `WAKEUP` + `svc power stayon true`；
  2. 自动亮度会在几秒内把背光调回来——必须关 `screen_brightness_mode`，并且每 2 秒重写一次 sysfs；
  3. 进程崩了背光就永久停在 0——所以黑屏前把「原亮度 / 原设置 / stayon」落盘到 `screen_blackout.json`，启动时自愈，收到 SIGTERM 时也还原。
- **触摸注入**：`input tap / swipe / text / keyevent`。坐标一律物理像素，越界直接拒（点歪一下就可能点到状态栏）。`input text` 用 `%s` 表示空格，引号和控制字符先清掉再拼 `sh -c`。按键只白名单放行 `home/back/recent/wakeup/power/音量…`，不给任意 keycode。

接口：`GET /api/screen`、`GET /api/screen/frame`（单帧 PNG）、`GET /api/screen/stream`（multipart）、`POST /api/screen/tap`（`{"x","y"}`）、`POST /api/screen/swipe`（`{"x1","y1","x2","y2","ms"}`）、`POST /api/screen/text`（`{"text"}`）、`POST /api/screen/key`（`{"key":"home"}`）、`POST /api/screen/blackout`（`{"enabled":true|false}`）、`POST /api/screen/wake`。

一加 8T（Android 11 / APatch）上背光节点是 `/sys/class/backlight/panel0-backlight/brightness`，屏幕 1080×2400；代码按 `/sys/class/backlight/*/brightness` 依次探测，不写死机型。

### 连接记录与新设备通知

`events.json` 记接入/离开，上限 300 条，面板显示最近 20 条。这里有两个刻意的设计：

- **首轮不刷屏**：进程刚起来时已经在线的设备记进在线表但不写 `join`，否则每次重启面板都会看到一屏「XX 接入」。
- **离开有 45 秒宽限**：WiFi 客户端会周期性休眠、RSSI 抖动导致短暂掉线，如果一消失就记 `leave`，记录里全是没有意义的抖动。超过 `leaveGrace` 才记一条离开。

`notify_join` 打开时，新设备接入会走安卓通知（和电量告警同一个通道），正文是「名称 连上了热点（MAC） · IP」。

### 接口

`GET /api/router`（策略 + 流量 + 记录 + 在线时长 + 能力探测）、`POST /api/router/isolation`、`POST /api/router/acl`（`{"mode","auto_macs"}`）、`POST /api/router/allow`（`{"mac","allowed"}`）、`POST /api/router/forward`（`{"action":"add|remove",...}`）、`POST /api/router/dns`、`POST /api/router/notify`、`POST /api/router/traffic`（`{"mac":""}` 清全部）、`POST /api/router/schedule`（`{"action":"add|remove|toggle"}`）。`/api/state` 里也会带上 `router` 策略与 `traffic` 汇总，前端不必多拉一次。

## 七、Magisk 操作按钮与一次性动作

点「操作」默认只打印状态（进程、地址、口令、接口、在线数）。

要执行动作，先把动作写进标记文件，再点「操作」：

```sh
echo restart > /data/adb/hotspot-panel/action   # 重启面板进程
echo stop    > /data/adb/hotspot-panel/action   # 停止服务（写 stop 标记）
echo start   > /data/adb/hotspot-panel/action   # 删除 stop 并拉起
echo on      > /data/adb/hotspot-panel/action   # 按配置开热点
echo off     > /data/adb/hotspot-panel/action   # 关热点
```

执行后标记文件自动删除。

---

## 八、自动化与排错工具

**一键全局限速**：热点配置卡底部填上下行（kbps），点「应用到全部」。对当前所有在线设备生效，之后新接入的设备也会自动继承这组值。两个都填 0 = 取消全部限速。

**定时关闭**：填分钟数点「设定」（最长 720 分钟，即 12 小时）。顶部标题旁会出现「定时关闭 · 剩余 25m」的倒计时；点「取消」或手动关热点都会撤掉计划。适合开热点给客人用、睡前忘了关的场景。

**备注**：点设备行末的「⋯」，在弹窗里给设备起名（如「客厅电视」），列表就按备注显示。备注存在 `config.json` 的 `names`，重启不丢。

**导出诊断**：模块卡里点「导出诊断」，下载一份 `hotspotd-diag-*.txt`，内容包含：

- 设备型号 / Android 版本 / 权限等级 / 热点接口
- 全部能力检查项（哪项 OK、哪项的原始报错）
- 内核模块是否加载（`sch_htb`、`cls_flower`、`xt_mac`、`nf_tables` 等）
- `iptables` / `tc` / `ip` / `iw` 版本与命令路径
- 当前 `HOTSPOT_BLOCK` 链与 `tc qdisc`
- SSID、加密、限速与封禁数量（密码只显示首尾字符）
- 最近 40 行后台日志

刷完机发现某个功能不生效，直接把这个文件发出来，比猜快得多。

**导出设备 CSV**：把当前设备列表导出成带 BOM 的 UTF-8 CSV，Excel 直接打开不乱码。字段含 MAC、备注、主机名、IP、厂商、在线时长、上下行累计字节、限速值、是否封禁。

---

## 九、排错

**面板打不开**

- `pidof hotspotd` 看进程在不在；不在看 `/data/adb/hotspot-panel/service.log`
- 端口被占：改 `config.json` 的 `port` 与 `listen`，然后 `echo restart > action`
- 手机开了 VPN/防火墙类应用，可能拦了 8080

**热点开关失败**

- 报 `Unknown command` 或 `can't find service`：该 ROM 阉割了 `cmd wifi start-softap`，只能用系统 UI 开热点，面板改为只读
- 面板会自动重试 `-b5` 紧凑写法，仍失败时把 toast 里的原始输出留着排查

**封禁不生效**

- Android 14+ 有些机型只剩 `nft`，`iptables` 是兼容层，`-m mac` 可能不可用。面板会返回原始报错
- 确认 `iptables -L FORWARD -n` 里有 `HOTSPOT_BLOCK` 跳转

**限速没反应**

- 下行靠 `sch_htb`、上行靠 `cls_flower`，部分内核没编进去
- 上行失败不影响下行；两者都失败时面板会显示具体报错

**设备列表为空**

- `dumpsys tethering` 拿不到就只剩 ARP，主机名会缺失
- 确认热点确实在跑：面板顶部状态应是「运行中」

**Android 15 / 16KB page 设备**

- arm64 二进制已按 64KB 段对齐（`readelf -l` 的 LOAD Align 为 0x10000），兼容 16KB page 内核
- 若启动即退出，看 `service.log` 的 `code=`

**开机自启和系统热点冲突**

- 模块等 `sys.boot_completed=1` 再启动，若仍冲突，把 `auto_start_hotspot` 设 false，只保留面板

---

## 十、安全说明

- 面板只监听局域网，**不要**把 8080 映射到公网
- 无 TLS，同网段可被嗅探；口令只用于挡误入和简单防护
- 登录 5 次错误锁 30 秒；cookie 用 HMAC-SHA256 签名，12 小时过期
- 配置与日志仅 root 可读（目录 0700，文件 0600）

---

## 十一、后续（App 版）

当前只交付 Magisk 模块。下一阶段 App 版计划：

- 有 root：直接 `su -c` 调同一套命令，等价于模块能力
- 无 root：走 Shizuku（`rish`，uid 2000 shell），能开关热点、读客户端列表，但踢设备 / 限速 / 封禁不可用，UI 自动置灰
- App 与模块共用同一份 JSON 契约，面板前端可直接复用

源码在 `src/`：`main.go` 入口，`probe.go` 能力探测，`collector.go` 采集，`parse.go` 解析，`service.go` 快照与差分，`actions.go` 规则下发，`api.go` 路由与鉴权。前端 `src/web/`（`index.html` / `style.css` / `app.js`）通过 `//go:embed` 打进二进制。

重新编译：

```sh
cd src
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o ../bin/hotspotd-arm64 .
CGO_ENABLED=0 GOOS=linux GOARCH=arm  GOARM=7 go build -trimpath -ldflags="-s -w" -o ../bin/hotspotd-armv7 .
```

本机预览（不需要安卓设备）：

```sh
./hotspotd -mock -data /tmp/hp-data -listen 127.0.0.1:8080
```

---

## 十二、v1.2.0 修掉的缺陷

这一版没加新功能，专门处理「用久了才会炸」的问题。

| 问题 | 后果 | 修法 |
| --- | --- | --- |
| 限速表/备注表/封禁表无锁读写 | 面板开着、又在改设置时，Go 会 fatal 掉进程（`concurrent map read and map write`） | 所有表的读写走加锁访问器，落盘时同一把锁序列化 |
| `lastError` 无锁 | 偶发读到写了一半的状态 | 独立锁 + `SetErr/Err` |
| 采样主流程里去跑 `tc` | 一次 `tc` 卡 10 秒，整块面板（含图表）一起卡住 | `tc` 挪到后台 worker，采集只投递任务，队列满了丢本轮（下一轮读最新值） |
| 没有在线设备时设全局限速 | 提示「已保存」但实际没落盘，重启就丢 | 先落盘再提示「设备接入后自动生效」 |
| 「仅重启热点」会撤掉定时关闭 | 设了 30 分钟后关，点了重启就静默取消 | 重启不再走「关闭热点」分支，只重启不动计划 |
| 诊断包里 `command -v "cmd wifi"` | 带空格的命令永远显示「未找到」 | 按首个词探测 |
| 密码打码按字节切片 | 中文密码被打成乱码 | 按 `rune` 取首尾 |
| CSV 里主机名以 `=` `+` `-` `@` 开头 | Excel 打开会被当公式执行（可被用来打外链） | 前缀 `'` 转义 |
| 非法 MAC 能进动作接口 | 脏数据写进配置，真机上生成注定失败的命令 | 入口校验 MAC，`all` 只允许 `limit` |
| 备注按钮被 `list_clients` 权限连坐 | 无该权限的设备上改备注点不动 | 备注是本地配置，不再受权限控制 |
| 封禁标签和限速标签同色 | 一眼分不清「被限速」和「被封禁」 | 封禁改红底 |
| 新设备时间表只增不减 | 长期开机内存缓慢增长 | 超 256 条且 24 小时未出现就清掉 |
| 诊断包在 mock 下缺配置段 | 没有真机时看不到密码打码/日志是否正常 | mock 也输出配置摘要与日志 |
| 弹窗里限速输入框顶出卡片右边缘 | `number` 输入的 min-content 宽度把 flex 行撑爆 | `min-width: 0`，两个输入并排，「应用限速」单独一行 |

自测方式（源码里带 `hotspot_test.go`）：

```sh
cd src
go test -race -count=1 ./...        # 7 组用例，含并发读写与定时计划保留
```

另外跑了一轮并发压测：3 条 SSE 长连接 + 30 轮 × 6 个接口（全局限速/封禁/备注/state/diag/CSV），带 `-race` 的二进制结果为 **0 条 DATA RACE**，进程存活，`config.json` 里的 `dev30`、`global 3000/50` 证明 30 轮全部落盘。

这些结论来自 mock 与本机压测，**真机行为仍需实测**：`cmd wifi start-softap` 是否被 ROM 阉割、内核有没有 `sch_htb`/`cls_flower`、Android 14+ 只剩 nft 时 `iptables -m mac` 还能不能用。刷上后点「导出诊断」把 txt 发出来最快。

---

## 十三、用 GitHub Actions 自测（不接手机能测到哪一步）

CI 能替掉一部分真机验证，但不是全部。分三层看：

| 层级 | 能不能在 CI 上跑 | 能证明什么 | 测不了什么 |
| --- | --- | --- | --- |
| 代码层 | 能，完全可靠 | 编译、`go vet`、`go test -race`、双架构静态链接与 16KB 对齐、面板接口端到端 | 与硬件相关的任何行为 |
| 规则层（netns） | 能（runner 有 root + 标准内核模块） | `tc htb/u32/ingress/flower` 与 `iptables -m mac` 在真实内核里**真限速、真丢包** | SoftAP 本身、ROM 阉割 |
| 设备层（模拟器） | 能，但只算冒烟 | 静态 Go 二进制在真实 Android 内核上能启动、能监听、能力探测不崩 | **模拟器没有 SoftAP**，热点开关/踢人/限速/封禁全测不了 |

结论：**GitHub Actions 替代不了真机，但能把「代码写错了」和「规则写错了」这两类问题挡在刷机之前。** 剩下的只有 ROM 与驱动那一层，必须真机。

仓库里已经放好：

```
.github/workflows/ci.yml     四个 job：build-test / e2e-panel / netns-rules / android-smoke
scripts/e2e-mock.sh          面板接口端到端断言（225 项，mock 模式，本机就能跑）
scripts/netns-rules.sh       在 ap/cl 两个命名空间之间真跑限速与封禁，实测速率与丢包
scripts/android-smoke.sh     把二进制推进模拟器跑起来，导出能力探测与诊断包
```

推到 GitHub 后 `push` / PR 自动跑；也可以 `workflow_dispatch` 手动点。`android-smoke` 标了 `continue-on-error`，因为模拟器镜像下载和 KVM 偶尔会抽风，失败只提示不算红灯。

本地怎么跑（不用 GitHub）：

```sh
# 1. 接口断言，任何机器都能跑
cd src && CGO_ENABLED=0 go build -trimpath -o ../bin/hotspotd-amd64 .
cd .. && ./scripts/e2e-mock.sh ./bin/hotspotd-amd64

# 2. 限速/封禁实测，需要 root 与内核模块
sudo ./scripts/netns-rules.sh

# 3. 模拟器冒烟，需要已连上的 adb 设备或模拟器
./scripts/android-smoke.sh ./bin/hotspotd-x86_64
```

`netns-rules.sh` 会先做能力预检：没有 `CAP_NET_ADMIN`、缺 `sch_htb`/`cls_flower`/`xt_mac`、或没有 `tc`/`iptables` 时输出 `SKIP` 并以 0 退出，不会在受限容器里假失败。

测法细节：用一对 veth 把两个命名空间连起来，cl 侧网卡 MAC 写成模块里用的那个地址，然后在 ap 侧下与模块**完全相同**的 `htb + u32 police`（下行）和 `ingress + flower src_mac police`（上行），用 curl 下载与裸 socket 上传测实际字节速率；封禁则是建 `HOTSPOT_BLOCK` 链按 MAC DROP，ping 观察丢包从 0% 到 ~100%，删规则后再看恢复。

截至这版的实际状态：`e2e-mock.sh` 225 项在本机全过；`netns-rules.sh` 在本地容器里因为缺 `CAP_NET_ADMIN` 只跑到 SKIP，**没有真跑过**，第一次 CI 结果要以日志为准；`android-smoke` 同样还没跑过。
