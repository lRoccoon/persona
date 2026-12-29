import {
  hasExtensionManagerFeature,
  HEALTH_MODULE_FEATURE,
  isOptInHubModuleAllowed,
  RECORDING_MODULE_FEATURE,
  WEEKLY_REVIEW_MODULE_FEATURE
} from './HubModules.ts';

/**
 * Pure TypeScript Settings v2 taxonomy, gating, routing, search, Hub status, and modified detection.
 *
 * Mirrors Web `web/src/views/settings-v2/registry.ts` and Apple `SettingsV2Registry.swift` without
 * any `@kit.*` / ArkUI imports so Node host unit tests import and exercise it directly.
 */

export type SettingsV2GroupId = 'preferences' | 'intelligence' | 'capabilities' | 'system';

export type SettingsV2AccessMode = 'unpaired' | 'demo' | 'offline' | 'paired';

export type SettingsV2CategoryId =
  | 'general'
  | 'appearance'
  | 'notifications'
  | 'assistant'
  | 'memory'
  | 'knowledge'
  | 'automation'
  | 'safety'
  | 'models'
  | 'agents'
  | 'repositories'
  | 'skills'
  | 'integrations'
  | 'modules'
  | 'devices'
  | 'hub'
  | 'labs';

export type SettingsV2HubBadgeTone = 'working' | 'needs' | 'danger' | 'positive' | 'neutral';

export type SettingsV2RouteKind = 'direct' | 'category';

export interface SettingsV2RouteTarget {
  kind: SettingsV2RouteKind;
  category: SettingsV2CategoryId;
  page: string;
}

export interface SettingsV2GroupMeta {
  id: SettingsV2GroupId;
  titleKey: string;
  assistantScoped: boolean;
}

export interface SettingsV2CategoryMeta {
  id: SettingsV2CategoryId;
  group: SettingsV2GroupId;
  titleKey: string;
  hintKey: string;
  assistantScoped: boolean;
  isHubRow?: boolean;
}

export interface SettingsV2EntryMeta {
  id: string;
  category: SettingsV2CategoryId;
  titleKey: string;
  assistantScoped: boolean;
  requiresPairedHub: boolean;
  requiresExtensionManager?: boolean;
  requiresRecordingModule?: boolean;
  requiresHealthModule?: boolean;
  requiresWeeklyReviewModule?: boolean;
  requiresScreenSharing?: boolean;
  requiresAlarms?: boolean;
  /** Direct native navigation page identifier (normally same as `id`). */
  routePage?: string;
  /** Non-empty cross-locale keywords to improve search discoverability across en/zh-Hans/ja. */
  searchTerms: string[];
  /** Auxiliary sub-entry only shown in search results while preserving single-entry category routing. */
  searchOnly?: boolean;
}

export interface SettingsV2VisibilityContext {
  pairedHub: boolean;
  /** Whether the paired hub currently has an active live connection; omitted defaults to `pairedHub`. */
  connected?: boolean;
  features: string[];
  hasExtensionManager?: boolean;
  isDemo?: boolean;
  hasScreenSharing: boolean;
  hasAlarms: boolean;
  advanced?: boolean;
}

export interface SettingsV2GroupSection {
  group: SettingsV2GroupMeta;
  categories: SettingsV2CategoryMeta[];
}

export interface SettingsV2SearchMatch {
  entry: SettingsV2EntryMeta;
  routePage: string;
}

export interface SettingsV2SearchResults {
  categories: SettingsV2CategoryMeta[];
  entries: SettingsV2SearchMatch[];
}

export interface SettingsV2AssistantSnapshot {
  memory_dreaming?: boolean;
  agents_highlights?: boolean;
  timeline_highlights?: boolean;
  intelligent_ui_v1?: boolean;
  owner_words_triage_enabled?: boolean;
  owner_reply_approval?: boolean;
  next_suggestions?: boolean;
  notes?: string;
  notes_effective?: string;
  main_tasks_quiet?: boolean;
  kb_topics?: boolean;
  start_requested_tasks?: boolean;
  main_supervises_own_tasks?: boolean;
  agent_tasks?: boolean;
  orchestration_policy?: string;
  permission_tier?: string;
  permission_tier_explicit?: boolean;
  permission_tiers?: string[];
  default_permission_mode?: string;
  meeting_attendance_default?: string;
  visual_answers_density?: string;
}

export interface SettingsV2DeviceState {
  language?: string;
  translationEnabled?: boolean;
  dictationChoice?: string;
  startPageKey?: string;
  appearance?: number;
  style?: string;
  accentId?: string;
  density?: string;
  textSizeChoice?: string;
  avatarId?: string;
  composerGlow?: boolean;
  returnSends?: boolean;
  hapticsEnabled?: boolean;
  alerts?: boolean;
  sshEnabled?: boolean;
  composerSettingsActive?: boolean;
  phoneChatsEnabled?: boolean;
}

export interface SettingsV2HubUpdatePayload {
  state?: string;
  channel?: string;
  version?: string;
  latest?: {
    newer?: boolean;
    version?: string;
  };
}

export interface SettingsV2HubBadge {
  label: string;
  tone: SettingsV2HubBadgeTone;
  hasDot: boolean;
}

export type SettingsV2Translator = (key: string) => string;

export const SETTINGS_V2_CATEGORY_PREFIX: string = 'v2_category:';

const GROUPS: SettingsV2GroupMeta[] = [
  { id: 'preferences', titleKey: 'settings_v2_group_preferences', assistantScoped: false },
  { id: 'intelligence', titleKey: 'settings_v2_group_intelligence', assistantScoped: true },
  { id: 'capabilities', titleKey: 'settings_v2_group_capabilities', assistantScoped: true },
  { id: 'system', titleKey: 'settings_v2_group_system', assistantScoped: false }
];

const CATEGORY_LIST: SettingsV2CategoryMeta[] = [
  // Preferences
  { id: 'general', group: 'preferences', titleKey: 'settings_v2_cat_general', hintKey: 'settings_v2_hint_general', assistantScoped: false },
  { id: 'appearance', group: 'preferences', titleKey: 'settings_v2_cat_appearance', hintKey: 'settings_v2_hint_appearance', assistantScoped: false },
  { id: 'notifications', group: 'preferences', titleKey: 'settings_v2_cat_notifications', hintKey: 'settings_v2_hint_notifications', assistantScoped: false },
  // Intelligence
  { id: 'assistant', group: 'intelligence', titleKey: 'settings_v2_cat_assistant', hintKey: 'settings_v2_hint_assistant', assistantScoped: true },
  { id: 'memory', group: 'intelligence', titleKey: 'settings_v2_cat_memory', hintKey: 'settings_v2_hint_memory', assistantScoped: true },
  { id: 'knowledge', group: 'intelligence', titleKey: 'settings_v2_cat_knowledge', hintKey: 'settings_v2_hint_knowledge', assistantScoped: true },
  { id: 'automation', group: 'intelligence', titleKey: 'settings_v2_cat_automation', hintKey: 'settings_v2_hint_automation', assistantScoped: true },
  { id: 'safety', group: 'intelligence', titleKey: 'settings_v2_cat_safety', hintKey: 'settings_v2_hint_safety', assistantScoped: true },
  // Capabilities
  { id: 'models', group: 'capabilities', titleKey: 'settings_v2_cat_models', hintKey: 'settings_v2_hint_models', assistantScoped: true },
  { id: 'agents', group: 'capabilities', titleKey: 'settings_v2_cat_agents', hintKey: 'settings_v2_hint_agents', assistantScoped: true },
  { id: 'repositories', group: 'capabilities', titleKey: 'settings_v2_cat_repositories', hintKey: 'settings_v2_hint_repositories', assistantScoped: true },
  { id: 'skills', group: 'capabilities', titleKey: 'settings_v2_cat_skills', hintKey: 'settings_v2_hint_skills', assistantScoped: true },
  { id: 'integrations', group: 'capabilities', titleKey: 'settings_v2_cat_integrations', hintKey: 'settings_v2_hint_integrations', assistantScoped: true },
  // System
  { id: 'modules', group: 'system', titleKey: 'settings_v2_cat_modules', hintKey: 'settings_v2_hint_modules', assistantScoped: false },
  { id: 'devices', group: 'system', titleKey: 'settings_v2_cat_devices', hintKey: 'settings_v2_hint_devices', assistantScoped: false },
  { id: 'hub', group: 'system', titleKey: 'settings_v2_cat_hub', hintKey: 'settings_v2_hint_hub', assistantScoped: false, isHubRow: true },
  { id: 'labs', group: 'system', titleKey: 'settings_v2_cat_labs', hintKey: 'settings_v2_hint_labs', assistantScoped: false }
];

function categoryMultilingualTerms(id: SettingsV2CategoryId): string[] {
  switch (id) {
    case 'general': return ['general', '常规', '一般', 'language', '语言', '言語', 'translation', '翻译', '翻訳', 'start', 'storage', 'about'];
    case 'appearance': return ['appearance', '外观', '外観', 'theme', 'display', '主题', '界面风格', 'テーマ'];
    case 'notifications': return ['notifications', '通知', 'alerts', 'quiet hours', 'urgent', '加急', '緊急', '免打扰'];
    case 'assistant': return ['assistant', '助手', 'アシスタント', 'profile', 'avatar', '头像', 'アバター', 'managers', '多助手'];
    case 'memory': return ['memory', '记忆', 'メモリ', 'about me', 'notes', '关于我', '私について', 'weekly review', '每周回顾'];
    case 'knowledge': return ['knowledge', '知识库', 'ナレッジ', 'topics', 'documents', '主题'];
    case 'automation': return ['automation', '自动化', '自動化', 'schedules', 'routines', '定时任务', 'triage', 'watches', 'follow-up', 'orchestration', 'autonomous', '自主', 'done close', 'idle close', 'inbox automation', 'inbox ai twin', 'ai twin', 'ai twin computer', 'command source', 'run-script', 'zero-token', 'unread quiet', '已完成自动关闭', '空闲关闭', '收件箱自动化', '收件箱 AI 分身', 'AI 分身', '运行电脑', '命令源', '脚本自动化', '未读折叠', '完了後停止', '受信トレイの AI 分身', 'コマンドソース', 'スクリプト自動化', '未読折りたたみ'];
    case 'safety': return ['safety', 'permissions', '安全', '权限', '権限', 'approval', 'privacy', '隐私', 'ledger', 'authorizations'];
    case 'models': return ['models', '模型', 'モデル', 'launchers', 'providers', '启动器', 'ランチャー'];
    case 'agents': return ['agents', 'agent', 'エージェント', 'claude', 'codex', 'agy', 'antigravity', 'folders', 'cli', 'template', 'templates', 'agent console', '模板', '控制台', 'テンプレート', 'コンソール'];
    case 'repositories': return ['repositories', 'repo', 'repos', 'git', 'github', 'gitlab', '代码库', '仓库', 'リポジトリ'];
    case 'skills': return ['skills', 'skill', 'cli', 'shared', 'saved prompts', '技能', '提示词', 'スキル', 'プロンプト'];
    case 'integrations': return ['integrations', '集成', '連携', 'channels', 'connectors', 'inbox sources', 'extensions', '频道', '连接器'];
    case 'modules': return ['modules', '模块', 'モジュール', 'meetings', '会议', '会議', 'live screen', 'health', 'alarms', 'xiaoyi'];
    case 'devices': return ['devices', '设备', 'デバイス', 'machines', 'computers', '电脑', 'pairing', 'diagnostics', 'node', 'engine'];
    case 'hub': return ['hub', 'update', '更新', 'ssh', 'connection', '连接', '接続'];
    case 'labs': return ['labs', '实验室', 'ラボ', 'experimental', 'preview', '预览', '实验'];
  }
}

const ENTRIES: SettingsV2EntryMeta[] = [
  // Preferences > General
  { id: 'phone_language_options', category: 'general', titleKey: 'phone_settings_language_dictation', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['language', 'dictation', 'locale', '语言', '听写', '言語', '音声入力'] },
  { id: 'translation', category: 'general', titleKey: 'translation', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['translation', 'translate', '翻译', '自動翻訳', '翻訳'] },
  { id: 'navigation_order', category: 'general', titleKey: 'navigation_order_title', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['navigation', 'start page', 'sidebar', 'tabs', '启动页', '导航', 'スタートページ', 'ナビゲーション'] },
  { id: 'storage', category: 'general', titleKey: 'storage', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['storage', 'cache', '存储', '缓存', 'ストレージ', 'キャッシュ'] },
  { id: 'about', category: 'general', titleKey: 'about', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['about', 'version', '关于', '版本', 'バージョン', 'について'] },

  // Preferences > Appearance
  { id: 'appearance', category: 'appearance', titleKey: 'phone_settings_display', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['appearance', 'display', 'text size', 'font', 'density', '外观', '显示', '字号', '外観', '表示'] },
  { id: 'phone_look_color', category: 'appearance', titleKey: 'phone_look_color', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['theme color', 'accent', 'color', '主题色', '颜色', 'テーマカラー'] },
  { id: 'phone_look_style', category: 'appearance', titleKey: 'phone_look_style', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['interface style', 'glass', 'classic', '界面风格', 'スタイル'] },
  { id: 'phone_look_scheme', category: 'appearance', titleKey: 'phone_look_scheme', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['light', 'dark', 'scheme', '浅色', '深色', 'ダーク', 'ライト'] },
  { id: 'phone_agent_layout', category: 'appearance', titleKey: 'phone_agent_layout', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['agents list layout', 'list display', '列表样式', 'レイアウト'] },
  { id: 'phone_look_conversation_layout', category: 'appearance', titleKey: 'phone_look_conversation_layout', assistantScoped: false,
    requiresPairedHub: false, searchOnly: true, searchTerms: ['conversation layout', 'topics', 'more menu', '会话布局', '话题', '会話レイアウト', 'トピック'] },

  // Preferences > Notifications (single-entry category routing directly to 'notifications')
  { id: 'notifications', category: 'notifications', titleKey: 'notifications', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['notifications', 'alerts', '通知', '提醒', 'アラート'] },
  { id: 'assistant_notifications', category: 'notifications', titleKey: 'notif_center_title', assistantScoped: false, requiresPairedHub: true, searchOnly: true,
    searchTerms: ['assistant notifications', 'quiet hours', 'inbox', '免打扰', '助手通知', 'おやすみ時間'] },
  { id: 'urgent_calls', category: 'notifications', titleKey: 'urgent_calls_title', assistantScoped: false, requiresPairedHub: true, searchOnly: true,
    searchTerms: ['urgent calls', 'ring', '加急来电', '響鈴', '緊急コール'] },

  // Intelligence > Assistant
  { id: 'assistant', category: 'assistant', titleKey: 'admin_identity', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['assistant', 'identity', 'profile', '助手资料', '身份', 'アシスタント'] },
  { id: 'phone_look_avatar', category: 'assistant', titleKey: 'phone_look_avatar', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['avatar', 'mochi', '头像', 'アバター'] },
  { id: 'managers', category: 'assistant', titleKey: 'admin_managers', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['managers', 'assistants', 'multi-assistant', '多助手', '管理员', 'アシスタント管理'] },

  // Intelligence > Memory
  { id: 'memory', category: 'memory', titleKey: 'admin_memory', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['memory', '记忆', 'メモリ'] },
  { id: 'about_me', category: 'memory', titleKey: 'settings_v2_about_me_title', assistantScoped: true, requiresPairedHub: true, routePage: 'assistant',
    searchTerms: ['about me', 'notes', 'persona notes', '关于我', '说明', '私について'] },
  { id: 'weekly_review', category: 'memory', titleKey: 'weekly_review_title', assistantScoped: true, requiresPairedHub: true, requiresWeeklyReviewModule: true,
    searchTerms: ['weekly review', '每周回顾', '週間レビュー'] },

  // Intelligence > Knowledge (single-entry category routing directly to 'phone_knowledge_selection')
  { id: 'phone_knowledge_selection', category: 'knowledge', titleKey: 'phone_knowledge_selection', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['knowledge', 'topics', '知识库', '知识', 'ナレッジ'] },

  // Intelligence > Automation
  { id: 'schedules', category: 'automation', titleKey: 'schedules', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['schedules', 'routines', 'cron', '定时任务', '定期タスク'] },
  { id: 'triage', category: 'automation', titleKey: 'triage', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['triage', 'session triage', '会话分流', 'トリアージ'] },
  { id: 'phone_agent_followup', category: 'automation', titleKey: 'phone_agent_followup', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['follow-up', 'followup', 'orchestration', 'autonomous', 'manual mark as read', 'command watches', 'park watch', 'auto approve', 'landing check', 'structured handoff', 'cursor', 'cursor-agent', 'discovered tools', 'stop completed agents', 'done close', 'idle close', 'completed idle', 'unread quiet', 'background unread', 'routine task unread', 'auto-settle unread', 'title prefix', 'inbox automation', 'command source', 'run-script', 'zero-token', '跟进', '编排', '全自主', '手动标为已读', '命令监控', '免审批', '验收落地', '结构化交接', '发现的工具', '已完成自动关闭', '空闲关闭', '未读折叠', '后台未读', '定时任务未读', '自动归拢', '收件箱自动化', '命令源', '脚本自动化', 'フォローアップ', 'オーケストレーション', 'コマンド監視', '引き継ぎ', '検出されたツール', '完了したAgentを自動停止', '完了後停止', '未読折りたたみ', 'バックグラウンド未読', 'コマンドソース', 'スクリプト自動化'] },
  { id: 'assistant_watches', category: 'automation', titleKey: 'assistant_watches_title', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['watches', 'watching for you', '盯事', '持续关注', '監視'] },
  { id: 'inbox_twin', category: 'automation', titleKey: 'inbox_twin_title', assistantScoped: true, requiresPairedHub: true, requiresExtensionManager: true,
    searchTerms: ['inbox ai twin', 'ai twin', 'ai twin computer', 'auto-start agent', '收件箱 AI 分身', 'AI 分身', '运行电脑', '受信トレイの AI 分身', 'AI 分身を実行するパソコン'] },

  // Intelligence > Safety
  { id: 'phone_default_permissions', category: 'safety', titleKey: 'phone_default_permissions', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['default permissions', 'permissions', '默认权限', '权限', 'デフォルト権限'] },
  { id: 'standing_authorizations', category: 'safety', titleKey: 'standing_auth_title', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['standing authorizations', 'grants', '长期授权', '常設許可'] },
  { id: 'owner_approval', category: 'safety', titleKey: 'owner_approval_title', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['owner approval', 'exact approval replies', '审批', '承認確認'] },
  { id: 'push_intercepts', category: 'safety', titleKey: 'push_intercepts_title', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['push intercepts', 'intercepts', '拦截', '通知攔截', '通知インターセプト'] },
  { id: 'ledger', category: 'safety', titleKey: 'ledger', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['ledger', 'sent on your behalf', '代发记录', '代理送信'] },
  { id: 'privacy', category: 'safety', titleKey: 'privacy', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['privacy', 'licenses', 'forget hub', '隐私', 'プライバシー'] },

  // Capabilities > Models
  { id: 'models', category: 'models', titleKey: 'phone_settings_models', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['models', 'providers', 'model', '模型', 'モデル'] },
  { id: 'launchers', category: 'models', titleKey: 'admin_launchers', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['launchers', 'runtime', 'cursor', 'cursor-agent', 'discovered tools', '启动器', '发现的工具', 'ランチャー', '検出されたツール'] },

  // Capabilities > Agents
  { id: 'phone_agent_options', category: 'agents', titleKey: 'settings_agent_options_title', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['agent', 'agent options', 'open preference', '打开偏好', 'エージェント設定'] },
  { id: 'phone_agent_folders', category: 'agents', titleKey: 'phone_agent_folders', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['agent folders', 'hidden folders', '隐藏目录', '文件夹', '非表示フォルダ'] },
  { id: 'phone_claude_config', category: 'agents', titleKey: 'phone_claude_config', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['claude', 'claude code', 'cli'] },
  { id: 'phone_codex_config', category: 'agents', titleKey: 'phone_codex_config', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['codex', 'openai', 'cli'] },
  { id: 'phone_agy_config', category: 'agents', titleKey: 'phone_agy_config', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['agy', 'antigravity', 'cli'] },
  { id: 'phone_agent_templates', category: 'agents', titleKey: 'native_templates_title', assistantScoped: false, requiresPairedHub: true,
    searchTerms: ['template', 'templates', 'agent console', 'default', 'plain', 'short', '模板', '控制台', '精简', 'テンプレート', 'コンソール'] },

  // Capabilities > Repositories
  { id: 'repositories', category: 'repositories', titleKey: 'repos_title', assistantScoped: true, requiresPairedHub: true, routePage: 'v2_category:repositories',
    searchTerms: ['repositories', 'repo', 'repos', 'git', 'github', 'gitlab', '代码仓库', '仓库', 'リポジトリ'] },

  // Capabilities > Skills
  { id: 'skills', category: 'skills', titleKey: 'skills_title', assistantScoped: true, requiresPairedHub: true, routePage: 'v2_category:skills',
    searchTerms: ['skills', 'cli skills', 'shared skills', '技能', 'スキル'] },
  { id: 'saved_prompts', category: 'skills', titleKey: 'saved_prompts_title', assistantScoped: true, requiresPairedHub: true,
    searchTerms: ['saved prompts', 'slash prompts', '常用提示词', '提示词', 'プロンプト'] },

  // Capabilities > Integrations
  { id: 'integrations', category: 'integrations', titleKey: 'integrations_v2_title', assistantScoped: true, requiresPairedHub: true,
    searchTerms: categoryMultilingualTerms('integrations').concat(['feishu', 'lark bot', 'token source', '飞书机器人', '令牌来源', 'トークン取得元']) },

  // System > Modules
  { id: 'phone_meeting_options', category: 'modules', titleKey: 'meetings', assistantScoped: false, requiresPairedHub: true, requiresRecordingModule: true,
    searchTerms: ['meetings', 'recording', 'feishu meeting', 'lark meeting', '会议', '录音', '飞书会议', '会議', 'Feishu ミーティング'] },
  { id: 'phone_live_screen', category: 'modules', titleKey: 'phone_live_screen', assistantScoped: false, requiresPairedHub: true, requiresScreenSharing: true,
    searchTerms: ['live screen', 'screen sharing', '实时画面', 'ライブ画面'] },
  { id: 'phone_health_reports', category: 'modules', titleKey: 'phone_health_reports', assistantScoped: false, requiresPairedHub: false, requiresHealthModule: true,
    searchTerms: ['health', 'health reports', '健康', '健康报告', 'ヘルス'] },
  { id: 'phone_native_alarms', category: 'modules', titleKey: 'phone_native_alarms', assistantScoped: false, requiresPairedHub: false, requiresAlarms: true,
    searchTerms: ['alarms', 'timers', '闹钟', '计时器', 'アラーム'] },
  { id: 'phone_xiaoyi', category: 'modules', titleKey: 'phone_xiaoyi', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['xiaoyi', '小艺', 'lockscreen'] },

  // System > Devices
  { id: 'machines', category: 'devices', titleKey: 'phone_machines', assistantScoped: false, requiresPairedHub: true,
    searchTerms: ['computers', 'machines', '电脑', '计算机', 'コンピュータ'] },
  { id: 'devices', category: 'devices', titleKey: 'devices', assistantScoped: false, requiresPairedHub: true,
    searchTerms: ['devices', 'signed-in devices', '设备', '已登录设备', 'デバイス'] },
  { id: 'phone', category: 'devices', titleKey: 'phone', assistantScoped: false, requiresPairedHub: true,
    searchTerms: ['this phone', 'phone data', '本机', 'この端末'] },
  { id: 'phone_pairing', category: 'devices', titleKey: 'phone_pairing', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['pairing', 'pair', 'hub', 'connect', '配对', '连接', 'ペアリング', '接続'] },
  { id: 'diagnostics', category: 'devices', titleKey: 'diagnostics', assistantScoped: false, requiresPairedHub: false,
    searchTerms: ['diagnostics', 'connection diagnostics', '诊断', '診断'] },
  { id: 'node_update', category: 'devices', titleKey: 'admin_node_update', assistantScoped: false, requiresPairedHub: true,
    searchTerms: ['node update', '节点更新', 'ノード更新'] },
  { id: 'engine', category: 'devices', titleKey: 'admin_machine_engine', assistantScoped: false, requiresPairedHub: true,
    searchTerms: ['engine', 'computer engine', '引擎', 'エンジン'] },

  // System > Hub
  { id: 'phone_hubs', category: 'hub', titleKey: 'phone_hubs', assistantScoped: false, requiresPairedHub: true,
    searchTerms: ['hub connection', 'saved hubs', 'hub', '连接', '接続'] },
  { id: 'sharing_links', category: 'hub', titleKey: 'sharing_links', assistantScoped: false, requiresPairedHub: true,
    searchTerms: ['share', 'sharing address', 'share links', '分享链接', '分享地址', '共有リンク', '共有アドレス'] },
  { id: 'hub_update', category: 'hub', titleKey: 'admin_hub_update', assistantScoped: false, requiresPairedHub: true,
    searchTerms: ['hub update', 'update hub', 'hub 更新', 'アップデート'] },
  { id: 'ssh', category: 'hub', titleKey: 'ssh_settings', assistantScoped: false, requiresPairedHub: true,
    searchTerms: ['ssh', 'ssh tunnel', 'tunnel', '隧道', 'トンネル'] },

  // System > Labs (single-entry category routing directly to 'labs')
  { id: 'labs', category: 'labs', titleKey: 'labs_title', assistantScoped: false, requiresPairedHub: true,
    searchTerms: ['labs', 'experimental', 'settings preview', 'chats first', '对话优先', 'チャットを優先', '实验室', '实验', 'ラボ'] }
];

function identityTranslator(key: string): string {
  return key;
}

function readRecordBool(raw: Record<string, Object>, key: string): boolean | undefined {
  const val = raw[key];
  return typeof val === 'boolean' ? val : undefined;
}

function readRecordString(raw: Record<string, Object>, key: string): string | undefined {
  const val = raw[key];
  return typeof val === 'string' ? val : undefined;
}

function readRecordStringArray(raw: Record<string, Object>, key: string): string[] | undefined {
  const val = raw[key];
  if (!Array.isArray(val)) return undefined;
  const out: string[] = [];
  for (let i = 0; i < (val as Object[]).length; i += 1) {
    const item = (val as Object[])[i];
    if (typeof item === 'string' && item.trim() !== '') {
      out.push(item.trim());
    }
  }
  return out.length > 0 ? out : undefined;
}

/** Converts a raw `/api/v1/assistant` payload record into a typed snapshot. */
export function assistantSnapshotFromRecord(raw?: Record<string, Object> | null): SettingsV2AssistantSnapshot {
  if (!raw) return {};
  return {
    memory_dreaming: readRecordBool(raw, 'memory_dreaming'),
    agents_highlights: readRecordBool(raw, 'agents_highlights'),
    timeline_highlights: readRecordBool(raw, 'timeline_highlights'),
    intelligent_ui_v1: readRecordBool(raw, 'intelligent_ui_v1'),
    owner_words_triage_enabled: readRecordBool(raw, 'owner_words_triage_enabled'),
    owner_reply_approval: readRecordBool(raw, 'owner_reply_approval'),
    next_suggestions: readRecordBool(raw, 'next_suggestions'),
    notes: readRecordString(raw, 'notes'),
    notes_effective: readRecordString(raw, 'notes_effective'),
    main_tasks_quiet: readRecordBool(raw, 'main_tasks_quiet'),
    kb_topics: readRecordBool(raw, 'kb_topics'),
    start_requested_tasks: readRecordBool(raw, 'start_requested_tasks'),
    main_supervises_own_tasks: readRecordBool(raw, 'main_supervises_own_tasks'),
    agent_tasks: readRecordBool(raw, 'agent_tasks'),
    orchestration_policy: readRecordString(raw, 'orchestration_policy'),
    permission_tier: readRecordString(raw, 'permission_tier'),
    permission_tier_explicit: readRecordBool(raw, 'permission_tier_explicit'),
    permission_tiers: readRecordStringArray(raw, 'permission_tiers'),
    default_permission_mode: readRecordString(raw, 'default_permission_mode'),
    meeting_attendance_default: readRecordString(raw, 'meeting_attendance_default'),
    visual_answers_density: readRecordString(raw, 'visual_answers_density')
  };
}

/** Converts a raw `/api/v1/hub/update` payload record into a typed payload. */
export function hubUpdatePayloadFromRecord(raw?: Record<string, Object> | null): SettingsV2HubUpdatePayload {
  if (!raw) return {};
  const latestRaw = raw['latest'];
  let latestNewer: boolean | undefined = undefined;
  let latestVersion: string | undefined = undefined;
  if (latestRaw && typeof latestRaw === 'object') {
    const latestRec = latestRaw as Record<string, Object>;
    latestNewer = readRecordBool(latestRec, 'newer');
    latestVersion = readRecordString(latestRec, 'version');
  }
  return {
    state: readRecordString(raw, 'state'),
    channel: readRecordString(raw, 'channel'),
    version: readRecordString(raw, 'version'),
    latest: latestNewer !== undefined || latestVersion !== undefined
      ? { newer: latestNewer, version: latestVersion }
      : undefined
  };
}

/**
 * Classifies the active Settings connection state into a closed set across all four client states:
 * - `demo`: local interactive demo workspace
 * - `unpaired`: no paired Hub profile yet
 * - `offline`: paired Hub currently unreachable
 * - `paired`: paired Hub connected
 */
export function resolveSettingsV2AccessMode(
  hasProfile: boolean,
  isDemo: boolean,
  connected: boolean
): SettingsV2AccessMode {
  if (isDemo) return 'demo';
  if (!hasProfile) return 'unpaired';
  return connected ? 'paired' : 'offline';
}

export function settingsV2Groups(): SettingsV2GroupMeta[] {
  return GROUPS.slice();
}

export function settingsV2CategoryMeta(category: SettingsV2CategoryId): SettingsV2CategoryMeta | undefined {
  return CATEGORY_LIST.find((item: SettingsV2CategoryMeta) => item.id === category);
}

export function isSettingsV2CategoryPage(page: string): boolean {
  if (!page.startsWith(SETTINGS_V2_CATEGORY_PREFIX)) return false;
  const raw = page.slice(SETTINGS_V2_CATEGORY_PREFIX.length);
  return CATEGORY_LIST.some((item: SettingsV2CategoryMeta) => item.id === raw);
}

export function parseSettingsV2CategoryPage(page: string): SettingsV2CategoryId | undefined {
  if (!page.startsWith(SETTINGS_V2_CATEGORY_PREFIX)) return undefined;
  const raw = page.slice(SETTINGS_V2_CATEGORY_PREFIX.length);
  const found = CATEGORY_LIST.find((item: SettingsV2CategoryMeta) => item.id === raw);
  return found ? found.id : undefined;
}

export function formatSettingsV2CategoryPage(category: SettingsV2CategoryId): string {
  return SETTINGS_V2_CATEGORY_PREFIX + category;
}

function entryVisible(entry: SettingsV2EntryMeta, ctx: SettingsV2VisibilityContext): boolean {
  if (entry.requiresPairedHub && !ctx.pairedHub) return false;
  if (entry.requiresExtensionManager) {
    if (ctx.isDemo === true) return false;
    const hasExtMgr: boolean = ctx.hasExtensionManager !== undefined
      ? ctx.hasExtensionManager === true
      : hasExtensionManagerFeature(ctx.features);
    if (!hasExtMgr) return false;
  }
  const liveConnected = ctx.connected ?? ctx.pairedHub;
  if (entry.requiresRecordingModule) {
    if (!isOptInHubModuleAllowed(RECORDING_MODULE_FEATURE, ctx.features, liveConnected)) return false;
  }
  if (entry.requiresHealthModule) {
    if (!isOptInHubModuleAllowed(HEALTH_MODULE_FEATURE, ctx.features, liveConnected)) return false;
  }
  if (entry.requiresWeeklyReviewModule) {
    if (!isOptInHubModuleAllowed(WEEKLY_REVIEW_MODULE_FEATURE, ctx.features, liveConnected)) return false;
  }
  if (entry.requiresScreenSharing && !ctx.hasScreenSharing) return false;
  if (entry.requiresAlarms && !ctx.hasAlarms) return false;
  return true;
}

/** Returns visible primary entries belonging to a category (excludes auxiliary search-only entries). */
export function settingsV2EntriesInCategory(
  category: SettingsV2CategoryId,
  ctx: SettingsV2VisibilityContext
): SettingsV2EntryMeta[] {
  return ENTRIES.filter((entry: SettingsV2EntryMeta) =>
    !entry.searchOnly && entry.category === category && entryVisible(entry, ctx)
  );
}

/** Returns visible categories within a group in canonical Settings v2 order. */
export function settingsV2CategoriesInGroup(
  group: SettingsV2GroupId,
  ctx: SettingsV2VisibilityContext
): SettingsV2CategoryMeta[] {
  return CATEGORY_LIST.filter((cat: SettingsV2CategoryMeta) =>
    cat.group === group && settingsV2EntriesInCategory(cat.id, ctx).length > 0
  );
}

/**
 * Returns non-empty Settings v2 group sections, optionally filtered to modified categories.
 */
export function settingsV2Sections(
  ctx: SettingsV2VisibilityContext,
  modifiedOnly: boolean = false,
  modified: Set<SettingsV2CategoryId> = new Set<SettingsV2CategoryId>()
): SettingsV2GroupSection[] {
  const result: SettingsV2GroupSection[] = [];
  for (let i = 0; i < GROUPS.length; i++) {
    const group = GROUPS[i];
    const cats = settingsV2CategoriesInGroup(group.id, ctx).filter((cat: SettingsV2CategoryMeta) =>
      !modifiedOnly || modified.has(cat.id)
    );
    if (cats.length > 0) {
      result.push({ group, categories: cats });
    }
  }
  return result;
}

/**
 * Resolves single-entry categories directly to their native page
 * and multi-entry categories to `v2_category:<id>` (`SettingsV2CategoryView`).
 */
export function resolveSettingsV2CategoryDestination(
  category: SettingsV2CategoryId,
  ctx: SettingsV2VisibilityContext
): SettingsV2RouteTarget {
  const visible = settingsV2EntriesInCategory(category, ctx);
  if (visible.length === 1) {
    const single = visible[0];
    return {
      kind: 'direct',
      category,
      page: single.routePage || single.id
    };
  }
  return {
    kind: 'category',
    category,
    page: formatSettingsV2CategoryPage(category)
  };
}

/**
 * Searches Settings v2 categories and individual entries across localized titles,
 * resource aliases (`phone_search_alias_<id>`), and canonical en/zh-Hans/ja terms.
 */
export function searchSettingsV2(
  rawQuery: string,
  ctx: SettingsV2VisibilityContext,
  translate: SettingsV2Translator = identityTranslator
): SettingsV2SearchResults {
  const query = rawQuery.trim().toLocaleLowerCase();
  if (!query) {
    return { categories: [], entries: [] };
  }
  const words = query.split(/\s+/).filter((word: string) => word.length > 0);
  if (words.length === 0) {
    return { categories: [], entries: [] };
  }

  const categories = CATEGORY_LIST.filter((cat: SettingsV2CategoryMeta) => {
    if (settingsV2EntriesInCategory(cat.id, ctx).length === 0) return false;
    const catTerms = categoryMultilingualTerms(cat.id);
    const haystack = [
      cat.id,
      translate(cat.titleKey),
      translate(cat.hintKey),
      catTerms.join(' ')
    ].join(' ').toLocaleLowerCase();
    return words.every((word: string) => haystack.includes(word));
  });

  const matchedEntries: SettingsV2SearchMatch[] = [];
  const seenIds: Set<string> = new Set<string>();
  for (let i = 0; i < ENTRIES.length; i++) {
    const entry = ENTRIES[i];
    if (!entryVisible(entry, ctx)) continue;
    if (seenIds.has(entry.id)) continue;
    const catMeta = settingsV2CategoryMeta(entry.category);
    const aliasKey = 'phone_search_alias_' + entry.id;
    const aliasText = translate(aliasKey);
    const cleanAlias = aliasText === aliasKey ? '' : aliasText;
    const haystack = [
      entry.id,
      entry.category,
      translate(entry.titleKey),
      cleanAlias,
      catMeta ? translate(catMeta.titleKey) : '',
      entry.searchTerms.join(' ')
    ].join(' ').toLocaleLowerCase();
    if (words.every((word: string) => haystack.includes(word))) {
      seenIds.add(entry.id);
      matchedEntries.push({
        entry,
        routePage: entry.routePage || entry.id
      });
    }
  }

  return {
    categories,
    entries: matchedEntries
  };
}

/**
 * Computes which Settings v2 categories currently have non-default user or assistant settings.
 */
export function modifiedSettingsV2Categories(
  assistantState?: SettingsV2AssistantSnapshot | null,
  deviceState?: SettingsV2DeviceState | null
): Set<SettingsV2CategoryId> {
  const result = new Set<SettingsV2CategoryId>();
  const dev = deviceState || {};

  // General (local preferences)
  if ((dev.language && dev.language !== 'default') ||
      dev.translationEnabled === true ||
      (dev.dictationChoice && dev.dictationChoice !== 'auto') ||
      (dev.startPageKey && dev.startPageKey !== 'auto')) {
    result.add('general');
  }

  // Appearance (local preferences)
  if ((dev.appearance !== undefined && dev.appearance !== 0) ||
      (dev.style && dev.style !== 'system') ||
      (dev.accentId && dev.accentId !== 'style') ||
      (dev.density && dev.density !== 'standard') ||
      (dev.textSizeChoice && dev.textSizeChoice !== 'standard') ||
      dev.composerGlow === true) {
    result.add('appearance');
  }

  // Assistant avatar
  if (dev.avatarId && dev.avatarId !== 'persona') {
    result.add('assistant');
  }

  // Notifications
  if (dev.alerts === false) {
    result.add('notifications');
  }

  // Hub
  if (dev.sshEnabled === true) {
    result.add('hub');
  }

  const ast = assistantState;
  if (!ast) {
    return result;
  }
  if (ast.main_tasks_quiet === false) {
    result.add('assistant');
  }
  if ((ast.notes && ast.notes.length > 0) ||
      (ast.notes_effective && ast.notes_effective.length > 0) ||
      ast.memory_dreaming === true) {
    result.add('memory');
  }
  if (ast.kb_topics === false) {
    result.add('knowledge');
  }
  if (ast.start_requested_tasks === false ||
      ast.main_supervises_own_tasks === true ||
      ast.agent_tasks === true ||
      ast.orchestration_policy === 'autonomous' ||
      ast.next_suggestions === true) {
    result.add('automation');
  }
  if (ast.owner_reply_approval === true) {
    result.add('safety');
  }
  if ((ast.permission_tier && ast.permission_tier !== 'default') ||
      (ast.default_permission_mode && ast.default_permission_mode !== 'default')) {
    result.add('safety');
  }
  if (ast.meeting_attendance_default && ast.meeting_attendance_default !== 'off') {
    result.add('modules');
  }
  if (ast.visual_answers_density && ast.visual_answers_density !== 'auto') {
    result.add('appearance');
  }
  if (ast.agents_highlights === true ||
      ast.timeline_highlights === true ||
      ast.intelligent_ui_v1 === true ||
      ast.owner_words_triage_enabled === true ||
      dev.phoneChatsEnabled === true) {
    result.add('labs');
  }

  return result;
}

/**
 * Resolves the status badge displayed on System > Hub using priority:
 * 1. Hub update available (`newer === true` or update-ready state)
 * 2. Hub offline / disconnected
 * 3. Connected (with Hub version when present, otherwise localized Connected label)
 */
export function resolveSettingsV2HubBadge(
  hubUpdate: SettingsV2HubUpdatePayload | undefined,
  connected: boolean,
  updateStatusMessage: string,
  translate: SettingsV2Translator = identityTranslator
): SettingsV2HubBadge {
  const latestNewer = hubUpdate?.latest?.newer === true;
  const state = hubUpdate?.state || '';
  if (updateStatusMessage) {
    return {
      label: translate(updateStatusMessage),
      tone: latestNewer || state === 'available' || state === 'ready' || state === 'update_available' ? 'working' : 'needs',
      hasDot: latestNewer || state === 'available' || state === 'ready'
    };
  }
  if (!connected) {
    return {
      label: translate('offline'),
      tone: 'neutral',
      hasDot: false
    };
  }
  const version = (hubUpdate?.version || '').trim();
  return {
    label: version ? version : translate('settings_v2_connected'),
    tone: 'positive',
    hasDot: true
  };
}
