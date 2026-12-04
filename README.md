# 热点管理面板 · Magisk 模块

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

顺手补了三个会让保护「看着开了其实没开」的漏洞。

- **系统把开关改回去**：有的 ROM 看到「在充电但电流为 0」会自己把 `charging_enabled` 写回 1，而旧逻辑 `stopped=true` 之后就不再写节点，于是电量一路涨到 100。现在定期核对节点实际值（60 秒一次，不每轮都读——原因见下一条），被改回就重写，并把重写次数显示在面板上（`rewrites`）。
- **重启后状态丢失**：`stopped` 只是内存布尔，进程重启后默认 false，可节点上还停在「停充」。这时电量如果在 76~79 之间就不会触发任何动作，手机一直充不进去，面板却显示「未停充」。现在探测到节点后先读实际值回填状态，并按「刚停充」给一个完整冷却窗口。
- **超时其实超不掉，轮询线程会停摆**：这是真机上最难查的一个。第一版加完冷却，实测设 10 分钟却 22 分钟才恢复；改成 1 分钟复测，仍然要 2 分钟，面板上的「还差 2 秒」能干挂一整分钟不动。原因是 `exec.CommandContext` 到点只 Kill 掉直接子进程，`os/exec` 却还在等内部管道那对读 goroutine 收到 EOF；安卓上 `sh -c` 拉起的孙进程继承了写端、自己没退，`Run()` 就永久卡在 `Wait` 上——**「4 秒超时」形同虚设**。停充后每轮都要读节点核对，正好踩中这条路径，整个后台轮询线程停摆十几分钟，冷却到期了也没人推进。修法是给命令加 `cmd.WaitDelay`（到期后最多再为 I/O 等 1 秒就强制收场），同时把核对从「每轮」降到「每 60 秒一次」、把轮询从 30 秒提到 5 秒。

顺带把冷却剩余从「上一轮存下的字符串」改成**按当前时间实时算**，否则面板会停在旧值上，看起来像卡死；状态里也加了 `tick_ago_s`（轮询心跳），超过 20 秒没动静面板就标黄提示后台卡住，下次再出这种事不用靠猜。

状态里新增 `min_interval_min`、`last_stop_at`、`last_resume_at`、`cooldown`（还剩多久）、`rewrites`、`tick_ago_s`、`hint`，面板那行直接显示「当前已停充 · 刚停止充电，冷却中，还差 7 分 12 秒才允许恢复」。老配置文件里没有这个字段，读出来是 0，加载时会自动补成 10 分钟，升级不用手动改。

接口：`GET /api/phone`（电量/信号/告警状态）、`GET|POST /api/phone/apn`（列表与 `{"id":n}` 切换）、`GET /api/phone/apn/diag`（APN 排障快照）、`POST /api/phone/alerts`、`POST /api/phone/charge`（`{"enabled","stop_at","resume_at","min_interval_min"}`）、`POST /api/phone/notify`（测试通知）。采集带 3 秒缓存，`/api/state` 每秒推送不会把 dumpsys 拉爆。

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
scripts/e2e-mock.sh          面板接口端到端断言（27 项，mock 模式，本机就能跑）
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

截至这版的实际状态：`e2e-mock.sh` 27 项在本机全过；`netns-rules.sh` 在本地容器里因为缺 `CAP_NET_ADMIN` 只跑到 SKIP，**没有真跑过**，第一次 CI 结果要以日志为准；`android-smoke` 同样还没跑过。
