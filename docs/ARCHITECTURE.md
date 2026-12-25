# 墨联 InkContacts 架构说明

## 结构

```
cmd/inkcontacts/     入口：TCP（CardDAV+直连网页）+ Unix Socket（飞牛统一网关）双监听，每日维护任务
internal/store/      文件存储：每用户一目录，联系人 .vcf，回收站/快照/变更日志/告警
internal/auth/       认证：users.json（主密码+设备专用密码哈希、主账号、共享权限）+ Basic Auth + 网关身份
internal/carddav/    CardDAV：服务发现、增量 sync-collection、批量删除保护、共享集合
internal/web/        网页管理（embed 内嵌）：联系人/智能整理/家庭共享/回收站/同步设置/用户管理
internal/vcard/      vCard 解析与编辑（保留未知字段，标签 CATEGORIES、收藏 X-FAVORITE）
internal/organize/   智能整理逻辑：号码规范化、重复检测、合并、无效筛选
internal/pinyin/     常用汉字拼音首字母映射（拼音检索）
```

只用 Go 标准库、零外部依赖，方便打包为飞牛 FPK（x86_64 / ARM64）。

## 数据布局

```
data/
  users.json                        用户、设备密码哈希、共享开关与权限
  <user>/contacts/<uid>.vcf         私人联系人（ETag 为内容 SHA-256）
  <user>/trash/<uid>.<时间戳>.vcf   回收站（30 天自动清理）
  <user>/snapshots/<id>/            数据快照（每日自动保留 7 天 + 手动）
  <user>/journal.log                变更日志（增量同步 sync-token 与删除墓碑）
  <user>/alert.json                 批量删除保护告警（首页展示）
  __shared__/contacts/...           家庭共享通讯录（伪用户目录）
```

多用户隔离：CardDAV 与网页只能访问认证用户自己的目录；共享通讯录按
users.json 中权限（read/edit）访问，主账号管理。CardDAV 路径：
`/dav/addressbooks/<user>/default/` 私人集合，`.../shared/` 共享集合。

## 关键机制

- **增量同步**：Put/Delete/恢复/快照恢复都追加 journal.log，seq 作 sync-token；
  sync-collection 带令牌只返回变更与 404 墓碑，无令牌全量。
- **批量删除保护**：CardDAV 删除滑动窗口计数，1 分钟内删超过 20 个或超过
  窗口开始时总数 30%（且至少 5 个）拦截后续删除并写告警；网页多选删除不受限。
- **每日维护**：启动及每小时检查——每用户每日自动快照（保留 7 天）、回收站过期清理。
- **设备密码**：主密码（initial）+ 每设备独立密码，单独吊销，记录最近使用；
  改主密码保留设备密码。
- **智能整理**：并查集按相同电话/邮箱/同名电话相似聚类，合并前自动快照，
  被合并者进回收站；号码规范化与无效清理同理可撤销。

## 网络监听与系统版本（0.4.2 审核整改）

- manifest 声明 `os_min_version = 1.1.3100`（飞牛统一网关最低系统版本，官方文档要求）。
- TCP 同步端口默认仅监听 IPv4：`net.Listen("tcp4", "0.0.0.0:<port>")`，不监听 `[::]`，
  避免公网 IPv6 暴露。安装/应用设置向导提供 `wizard_ipv6` switch（默认关，含风险提示），
  回调归一化写入 var 目录 `ipv6.conf`，`cmd/main` 以 `INK_IPV6` 传给程序；
  开启后 `net.Listen("tcp", "[::]:<port>")` 双栈。同步设置页显示当前监听状态。

## 已知限制

- **HTTPS**：服务本身只监听 HTTP，iOS 对明文 CardDAV 挑剔；外网同步需
  域名证书/PassNAT/穿透 HTTPS（同步设置页有提醒）。
- vCard 原样存储，不做 3.0/4.0 转换；网页可编辑昵称/地址/职位/头像（PHOTO，上传自动裁剪压缩为 256×256 JPEG），列表与详情显示真实头像，无头像以首字呈现。
- **修改历史**：每用户 history.jsonl 记录时间/操作/来源（网页/CardDAV/导入），上限 1000 条，详情页查看；与增量同步 journal 分开。
- **CSV**：internal/csvio 中英文表头映射导入，导出带 BOM。
- 拼音首字母只覆盖常用字，未收录汉字不参与拼音检索（姓名搜索不受影响）。
- 同步冲突靠 ETag/If-Match 返回 412 由客户端处理，未做服务端自动合并。
