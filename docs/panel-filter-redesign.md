# Panel 筛选审计与重设计草案

审计日期：2026-11-05。代码基线：`2f62d6e`。
状态：代码审计与设计草案，尚未修改产品筛选行为。
已确认偏好：保留近期窗口；类型与时间范围必须可以分别调整。
审计范围：InfoHub 所有导航页及其分栏、详情、搜索、只读 Viewer；MiaoDaily 的独立适配器不在本次逐行审计范围内。

## 1. 当前规则

表中“数量”是返回上限，不代表匹配总数。除特别说明外，没有翻页或加载更多。

| 页 / panel | 实际筛选、排序和上限 | 已有可调整项 |
| --- | --- | --- |
| Today / To do | open 的 todo、question、decision。集合 A：`coalesce(due_at,start_at) <= 未来7天`，不限过去时间，按 due 排序，最多100。集合 B：证据时间区间与最近7天相交，按 activity 排序，最多80；A+B按ID去重。For me 下额外补入全部个人 open todo，不受时间限制，再排序 | 全局 mine/all；类型、时间、数量不可调 |
| Today / Events | open event；`coalesce(due_at,start_at) <= 未来7天`，按 due 先取100，再剔除 start_at 早于1小时前者；另列 start_at 为空的 open event，最多300 | 全局 mine/all |
| Today / Flagged, not sorted yet | 最近3天的 P0/P1 消息，done=0，未关联任何 unit；先按优先级和消息时间取400，再用非 trivial 且 actionable 或 mentions_me 筛选，最终取50 | 无；不遵守全局 mine/all |
| Todos / Open todos | kind=todo、open、按 due 排序、最多300；不限时间 | 全局 mine/all |
| Todos / Recently done | kind=todo、done、按 activity 排序、最多50；实际没有“最近”时间窗口，也不是按完成时间排序 | 全局 mine/all |
| Calendar / Events | kind=event，未指定 status 因而含 open+done；按 due 先取300，再筛选 start_at >= 过去24小时；没有未来上限。另加 start_at 为空的 open event，最多300 | 全局 mine/all |
| Calendar / Deadlines | 自身 tag 为 type:deadline、open，按 due 排序，最多200；不限时间与 kind，也不要求 due_at 非空 | 无；遗漏 mine 参数，不遵守全局范围 |
| Live / Conversations | closed=0、policy=watch 的 segment；按 end_at 倒序，最多40。每段排除 sticker/system 后取最新12条消息 | 无；不遵守全局范围，没有时间窗口 |
| Groups / Chat cards | 默认最近72小时，消息 policy 属于 watch/digest/store，按 source/account/channel 聚合。关键词匹配消息、群名或发送者。优先watch，再按重要消息数、总消息数，先取60个群；前端再筛来源、群/私聊、policy | 关键词、24/72/168/720小时或全部、来源、群/私聊、policy；只在页面内存保留 |
| Groups / Highlights & units | 只为上述前30个群补充：4条非sticker/system高优先级消息、6个直接关联unit（排除digest，未限制unit状态） | 无独立设置；第31至60个群没有这些补充 |
| Groups / Expanded messages | 当前群、当前小时范围，取最新180条；接口允许1至500条。展开缓存按群标识，不含时间范围 | 继承时间选项，但已展开缓存可能仍是旧窗口 |
| Explore / List | tags、kind、status、关键词、days、roots、mine；排序可调；固定取400，API允许1至1000 | 除数量外主要条件可调，并保存到localStorage |
| Explore / Graph | 与List使用相同种子查询；可附加最多400个一跳上下文节点，上下文只排除dropped、不服从种子全部条件 | 共用筛选；另有context与布局控件 |
| Explore / Gantt | 与List查询相同unit；以证据起止或创建时间绘制，按时间窗口裁剪，剔除无有效时间的条目，再按起止时间排序 | 共用筛选；缩放保存本地；展示顺序不沿用List排序 |
| Explore / Tag selector | /api/tags 仅接受days/prefix；最多300个标签，每个namespace前端再显示40个。计数不跟随关键词、kind、mine等全部条件 | 点选标签；没有完整标签搜索或翻页 |
| Saved view / 每个自定义页 | YAML配置tags/kind/status/order/mine，固定300；全局范围被明确忽略，未设置mine即全部；不传时间条件 | 页面没有编辑器；配置文件修改 |
| Global search / Units | 全历史、排除dropped，标题/摘要关键词匹配、activity排序，最多60 | 只有关键词；不继承当前panel筛选 |
| Global search / Messages | 全历史，长度>=3走FTS短语匹配，否则text/channel_name LIKE；最新60条，不限制done/policy | 只有关键词 |
| Global search / People, chats, tags | 名称LIKE；人/群按消息数、标签按次数，各60。标签排除dropped关联；人/群不继承mine或时间范围 | 只有关键词 |
| Chat / Conversation | 当前内存对话；请求只传messages。工具自行给查询参数，不继承全局mine或Explore筛选 | 自然语言；无显式查询范围控件 |
| Chat / Retrieval tools | list_units 默认30、最大50；search 每类15；get_graph 默认20、最大50个种子并可带邻居；list_tags 默认50、最大100。brief默认7天但todo不限时间，event只检查开始不早于1小时前，其他类型才套最近窗口 | 工具参数可调，UI中不显式呈现这些限制 |
| Status / Overview | 总量统计排除dropped unit；消息分源统计固定24小时；健康状态是每个layer/source最新记录；AI用量后端7行、前端5行（不一定等于5天） | 无 |
| Status / Run log | 最新150条运行记录，按finished_at与id倒序 | 无来源、状态、时间、数量控件 |
| Status & Settings / Codex tasks | 非deleted任务最新100；未入队请求为本人发出的watch消息、以@infohub开头且无任务关联，先取100再验证前缀。状态计数覆盖全部非deleted任务，不只显示的100条 | 有任务操作；无列表筛选 |
| Settings / Chats | 后端先按最近30天消息数、总量取400个群，前端再按群名与All/Groups/Direct/Active30d/Muted/policy筛选 | 群名、单选模式；重建页后重置，不可调30天/400上限 |
| Settings / VIP | 查询人名，最多12个候选；与全局scope无关 | 搜索词 |
| Settings / Schedules & other settings | schedules直接读取配置列表；备份、AI、个人信息等是配置表单，不使用unit筛选规则 | 编辑各自配置；不应被内容筛选隐藏 |
| Unit detail / Expanded evidence | 直接关联消息按sent_at升序取200，即最早200条；关联子unit按depth递归。详情不继承当前列表过滤 | 展开层级由请求决定；没有消息分页 |

## 2. 公共语义与不一致

源码入口：`infohub/apps/web/index.html` 的 `TABS`、`exploreQuery`、`viewTab`、`viewerApi`；`infohub/apps/server.py` 的 `today`、`summary`、`unit_query_params`、`graph`、`search_all`、`status`；`infohub/organize/units.py` 的 `query`、`_overlapping_rows`；`infohub/apps/chat.py` 的 `_run_tool`。

1. **时间语义不统一**：unit查询的days/since实际是自身及后代消息的最早至最晚时间区间相交，无消息回退created_at；不是updated_at，也不是“窗口内确实有一条消息”。跨度很长但中间没有消息的topic也可能匹配。排序activity又使用last_activity_at/updated_at。
2. **范围控件不统一**：Today部分分栏、Todos、Calendar部分分栏、Explore遵守SCOPE；其他页不遵守。顶部控件却一直显示，用户无法从外观判断是否生效。
3. **Today默认范围配置可能失效**：前端从localStorage读取scope，否则固定mine，而且请求总是显式传scope；后端apps.today_scope仅在未传参数时使用。
4. **标签语义**：同namespace OR、跨namespace AND；kind多选OR，其余维度AND。source标签包含后代证据来源，其他标签和for_me只看unit自身。
5. **For me不是精确负责人**：来自自身消息、私聊、@本人、homework/deadline标签或匹配本人姓名的人物标签等条件。不能把它解释成“明确分配给我”。
6. **默认状态**：U.query未传status时排除dropped，仍包含done；`status=all`则包含dropped。Calendar没有显式status，与Today事件的open规则不同。
7. **提前截断会漏结果**：Calendar/Today事件、Groups、Settings群列表先limit后筛选。与“筛选完整集合再取一页”不同。
8. **计数不是完整性证明**：大部分panel只显示返回条数，没有total/has_more。Graph matched_count也是已截断种子数；用户无法判断是否还有结果。
9. **旧个人todo例外破坏时间可预测性**：Today个人todo不受7天窗口限制，但question/decision受限。unit 826正是open、for_me=1、无due、证据止于10月28日的question，被7天窗口排除。
10. **未整理消息不等于待处理unit**：Today第三栏关联到任何unit即被排除，无论该unit是topic、question还是已完成。后续应明确叫“未归类重要消息”，不与任务遗漏混为一谈。
11. **Viewer语义漂移**：anonymous viewer预取最多1000个unit，浏览器只在快照内过滤；其days使用last_activity_at，tags只匹配自身，未实现roots/context等服务器语义。即使同名控件，也不能保证与dashboard一致。
12. **详情截断方向**：最早200条消息可能让用户看不到近期证据；与Groups“最新180条”不同。

## 3. 重设计原则

- 保留近期窗口。每个panel单独配置类型、时间、状态、范围；不隐式豁免todo的年龄。
- 共用筛选模型，但不强迫消息、unit、事件、任务日志使用相同字段。
- 先完成全部过滤，再排序、计算总数、分页；UI不承担业务过滤。
- 同一查询结果集用于List/Graph/Gantt；Graph上下文单独计数并明确标识。
- panel显示当前有效条件与“已显示N / 匹配M”。空状态提供清除筛选、扩大时间范围，不能直接断言“没有待办”。
- 支持按unit ID检查“为何未显示”：类型、状态、范围、时间、标签条件是否匹配；以及是否在其他分页。不把limit说成过滤条件。
- 日期采用配置时区；区分滚动过去N天与自然日区间。服务端计算一次now供本次全部查询共用。
- 筛选不改变unit原始类型、for_me、done或数据保留策略；不要为了让条目出现而改写数据。

## 4. 建议开放的选项

| Panel | 建议可调项 | 初始默认值（草案） |
| --- | --- | --- |
| Today / 待处理 | kind多选、status多选、mine/all、活动窗口、截止窗口、逾期/无截止项、关键词、标签、排序 | open；todo/question/decision；过去7天；未来7天截止；逾期纳入；默认范围读取Settings |
| Today / 事件 | mine/all、事件日期范围、进行中、已结束宽限、无日期事件、状态 | open；今天至未来7天；含进行中；无日期单独分组 |
| Today / 未归类消息 | 消息时间、优先级、来源/群、个人相关条件、是否仅未关联unit、是否排除琐碎消息 | 过去3天；P0/P1；未处理且未归类 |
| Todos | 类型、状态、活动时间、截止日期、范围、排序；Open/Done各自时间默认值 | open全历史；done过去30天。真正按完成时间需增加completed_at |
| Calendar | 事件日期范围、状态、范围、无日期；Deadlines单独设置日期/逾期/无截止项 | 事件按日期范围含进行中；Deadlines继承本panel范围，不再无意忽略mine |
| Groups | 消息时间、关键词、来源、账号、群/私聊、policy、排序；展开消息分页 | 过去3天；筛选在服务端聚合与limit之前执行 |
| Explore | 保留现有项；新增自定义日期、时间依据、分页大小、完整标签搜索 | 保留当前习惯；首次设置明确“证据区间相交” |
| Live | 来源/群、policy、时间、segment状态、排序、分页 | open watch；可选最近活跃窗口，默认不限时间以保留悬而未结的segment |
| Saved views | 编辑/另存为/重命名/删除；完整保存查询、显示模式、scope继承模式 | 可由任一unit panel另存；允许覆盖或继承个人默认范围 |
| 全局搜索 | 数据类型、状态、时间、mine/all、来源/群、每类分页 | 默认全局；可显式选择“沿用当前panel条件” |
| Chat | 明确“全库 / 当前panel条件”；检索参数与截断提示 | 默认全库，与现有行为一致；仅向读工具传查询范围，不自动约束写操作 |
| Status / 日志 | 起止日期、来源、layer、成功/等待/错误、排序、分页 | 最近150条作为页大小上限草案；统计时间单独可调 |
| Codex tasks | 任务状态、来源/群、更新时间、关键词、分页 | 非deleted；活动任务与历史任务分开 |
| Settings / 群管理 | 来源、账号、policy、群/私聊、静音、活跃窗口、关键词、分页 | 全部群；30天只作活跃指标，不是隐式排除规则 |
| 详情消息 | 最新/最早、消息时间、分页 | 最新一页；可继续加载历史 |

Today待处理的组合逻辑建议显式保存为：

`范围 AND 类型 AND 状态 AND 标签/关键词 AND (活动窗口匹配 OR 截止窗口匹配 OR 纳入的逾期项)`

“无截止日期”不等于不受时间限制：无due项仍须匹配活动窗口。需要只看近期活动时，可关闭截止窗口及逾期分支。类型选择与时间设置独立，任何类型都不自动绕过时间窗口。

关于unit 826：当前7天仍排除它；把Today活动窗口改为14天且包含question即可显示。这是用户所选“保留近期窗口”的预期，不应偷偷改成无限期保留。

## 5. 控件与保存

- 每个panel标题旁放筛选图标，打开紧凑筛选区；常用的类型、范围、时间直接可见，标签/排序/分页放高级项。
- 类型和状态用多选；时间用“7天/14天/30天/全部/自定义”；截止范围和活动范围分别命名，不共用一个含糊的Days。
- 当前顶部scope改为“个人默认范围”，panel可选择继承或覆盖。无scope语义的页面不显示该控件。
- 优先级：URL显式参数 > 当前panel已保存偏好 > 用户默认值 > 系统预设。
- 需要持久化的配置：panel ID、schema version、查询、排序、页大小、显示模式、scope继承方式。分页游标、展开缓存不作为长期偏好。
- 不引入与现有配置并行的数据库：复用Settings持久化机制，localStorage仅作兼容迁移或快速缓存。刷新与桌面重启后条件保留。
- 提供“恢复该panel默认值”和“保存为视图”；恢复一个panel不清空其他panel。
- 改变Groups的时间或其他查询条件时，展开消息缓存按完整查询键失效。

## 6. 实现顺序与验收

1. 定义统一查询参数、时间语义、scope继承与响应格式：items、total、has_more、next_cursor、effective_filters、as_of。不同数据类型使用不同查询适配器。
2. 先落地Today三个分栏的可调筛选与保存，删除个人todo隐式年龄例外；用unit826和边界数据验证7/14天切换。
3. 迁移Todos/Calendar/Explore/Saved views；把事件过滤移到分页前，事件进行中判断使用end_at，有缺失时明确回退策略。
4. 迁移Groups/搜索/Settings群管理/Live/Status与任务列表；保证total与内容同条件。
5. 统一Viewer可支持的语义；快照明确显示其覆盖范围，缺失数据不能通过浏览器筛选补全。
6. 桌面与移动端验证筛选布局、持久化、空状态、翻页、重置及分享URL。

验收用例：超过旧100/300/400上限的数据仍可检索；跨7天边界；无due但有start；ongoing event开始早于宽限但尚未结束；done/dropped；空类型集合；仅非首页群匹配；Graph上下文不计入匹配总量；Groups展开后改变窗口；自定义视图继承/覆盖scope；本地时间边界；无数据与有数据但被筛选排除的区别。

## 7. 尚待设计决定

- Today默认kind是否继续包含decision：通常decision是决策记录，不一定是待办。当前草案保留旧默认，待UI重设计时确认。
- 未完成todo是否与question一样遵守活动窗口：本草案按用户选择统一遵守；逾期分支独立可开关。
- “活跃时间”是否默认继续使用证据区间相交，还是窗口内实际消息存在：前者兼容图谱，后者更符合日常“最近活跃”的理解。
- 对已完成历史任务做时间过滤前，是否增加completed_at及旧数据的未知值处理，不用updated_at冒充完成时间。

本次只有审计与设计文档变更；未改数据库、默认值或线上页面，未执行发布。
