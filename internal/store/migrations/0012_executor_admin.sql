-- T017/S01 增量迁移：下发器模板与评分表的统一存储，替代 config.yaml 的 executors 块
-- 与 reference/executor-dispatch.md 的 Markdown 跑分表，让运行时直接查表而不解析文件。
-- 种子取自 defaultExecutorTemplates() 的 5 套外部 CLI 模板与 executor-dispatch.md 第 1 节的 17 行跑分。

CREATE TABLE executor_templates (
    name             TEXT    NOT NULL PRIMARY KEY,
    host_kind        TEXT    NOT NULL CHECK (host_kind IN ('external_cli', 'self')),
    command          TEXT    NOT NULL DEFAULT '',
    args_json        TEXT    NOT NULL DEFAULT '[]',
    stdin_args_json  TEXT    NOT NULL DEFAULT '[]',
    prompt_mode      TEXT    NOT NULL DEFAULT 'arg' CHECK (prompt_mode IN ('arg', 'stdin', 'stdin_agy_stream', 'file')),
    env_json         TEXT    NOT NULL DEFAULT '{}',
    wsl              INTEGER NOT NULL DEFAULT 0 CHECK (wsl IN (0, 1)),
    wsl_proxy_script TEXT    NOT NULL DEFAULT '',
    log_format       TEXT    NOT NULL DEFAULT 'plain' CHECK (log_format IN ('claude', 'codex', 'kimi', 'plain')),
    result_mode      TEXT    NOT NULL DEFAULT 'stdout_json' CHECK (result_mode IN ('file', 'stdout_envelope', 'stdout_stream', 'stdout_json')),
    require_schema   INTEGER NOT NULL DEFAULT 0 CHECK (require_schema IN (0, 1)),
    idle_timeout_sec INTEGER NOT NULL DEFAULT 900,
    updated_at       INTEGER NOT NULL
);

-- 评分表与模板表按 template_name 逻辑关联，不设外键：self 的 5 个内部档位共用宿主 self，
-- 模板行可由用户后续接入，评分行允许先于模板存在（与 Markdown 表的补录习惯一致）。
-- 同一模板下档位名唯一，作为逻辑主键。
CREATE TABLE executor_scores (
    template_name      TEXT    NOT NULL,
    tier_name          TEXT    NOT NULL,
    coord              TEXT    NOT NULL,
    price              INTEGER NOT NULL,
    token_quota        INTEGER NOT NULL,
    intelligence_index REAL,
    swe_atlas_qna      REAL,
    terminal_bench     REAL,
    frontier_code      REAL,
    score_source       TEXT    NOT NULL CHECK (score_source IN ('measured', 'user_given', 'folded')),
    score_source_note  TEXT    NOT NULL DEFAULT '',
    readiness          TEXT    NOT NULL CHECK (readiness IN ('ready', 'disabled', 'stopped')),
    updated_at         INTEGER NOT NULL,
    PRIMARY KEY (template_name, tier_name)
);

CREATE INDEX idx_executor_scores_template ON executor_scores (template_name);

INSERT INTO executor_templates (
    name, host_kind, command, args_json, stdin_args_json, prompt_mode, env_json,
    wsl, wsl_proxy_script, log_format, result_mode, require_schema, idle_timeout_sec, updated_at
) VALUES
(
    'claude', 'external_cli', 'claude',
    '["-p","{prompt}","--add-dir","{project}","--dangerously-skip-permissions","{coord}","--json-schema","{schema}","--output-format","stream-json","--verbose"]',
    '["-p","--add-dir","{project}","--dangerously-skip-permissions","{coord}","--json-schema","{schema}","--output-format","stream-json","--verbose"]',
    'arg', '{}', 0, '', 'claude', 'stdout_stream', 1, 900,
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'agy', 'external_cli', 'agy',
    '["-p","{prompt}","--add-dir","{project}","--dangerously-skip-permissions","{coord}","--json-schema","{schema}","--output-format","stream-json"]',
    '["--input-format","stream-json","--add-dir","{project}","--dangerously-skip-permissions","{coord}","--json-schema","{schema}","--output-format","stream-json"]',
    'arg', '{}', 0, '', 'claude', 'stdout_stream', 1, 900,
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'agy-wsl', 'external_cli', 'wsl.exe',
    '["--","bash","-l","-s","--","-p","{prompt}","--add-dir","{project}","--dangerously-skip-permissions","{coord}","--json-schema","{schema}","--output-format","stream-json"]',
    '["--","bash","-l","-s","--","--input-format","stream-json","--add-dir","{project}","--dangerously-skip-permissions","{coord}","--json-schema","{schema}","--output-format","stream-json"]',
    'arg', '{}', 1, '~/.wsl_proxy.sh', 'claude', 'stdout_stream', 1, 900,
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'codex', 'external_cli', 'codex',
    '["exec","{coord}","-C","{project}","--json","-c","model_reasoning_summary=\"detailed\"","--dangerously-bypass-approvals-and-sandbox","--output-schema","{schema}","-o","{result}","{prompt}"]',
    '["exec","{coord}","-C","{project}","--json","-c","model_reasoning_summary=\"detailed\"","--dangerously-bypass-approvals-and-sandbox","--output-schema","{schema}","-o","{result}"]',
    'arg', '{}', 0, '', 'codex', 'file', 1, 900,
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'kimi', 'external_cli', 'kimi',
    '["-p","{prompt}","--add-dir","{project}","{coord}","--output-format","stream-json"]',
    '[]',
    'arg', '{"KIMI_MODEL_THINKING_EFFORT":"max"}', 0, '', 'kimi', 'stdout_stream', 0, 900,
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
);

INSERT INTO executor_scores (
    template_name, tier_name, coord, price, token_quota, intelligence_index,
    swe_atlas_qna, terminal_bench, frontier_code, score_source, score_source_note, readiness, updated_at
) VALUES
(
    'claude', 'Fable 5.1', 'claude --model claude-fable-5-1', 10, 25, 53,
    66.4, NULL, NULL, 'measured', 'Artificial Analysis 实测；Terminal-Bench 与 FrontierCode 缺分，缺任一项的档位不参与选型', 'disabled',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'claude', 'Opus 5.5', 'claude --model claude-opus-5-5', 5, 50, 58,
    65.9, 59.1, 46.9, 'measured', 'Artificial Analysis 实测', 'stopped',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'claude', 'Sonnet 5.5', 'claude --model claude-sonnet-5-5', 3, 100, 56,
    64.2, 65.2, 41.9, 'measured', 'Artificial Analysis 实测', 'stopped',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'claude', 'Haiku 5.5', 'claude --model claude-haiku-5-5', 1, 200, 43,
    33.9, 33.3, 34.9, 'measured', 'Artificial Analysis 实测', 'stopped',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'codex', 'GPT-6.3 Astra high', 'codex -m gpt-6.3-astra -c model_reasoning_effort=high', 3, 60, 64,
    55.1, 66.2, 44.6, 'measured', 'Artificial Analysis Codex 榜单 max 档实测，智能指数取 Intelligence Index v5.0.2；下发使用 high 档', 'ready',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'codex', 'GPT-6.2 Sol high', 'codex -m gpt-6.2-sol -c model_reasoning_effort=high', 4, 60, 57,
    46.2, 58.1, 41.5, 'measured', 'Artificial Analysis Codex 榜单 max 档实测，智能指数取 Intelligence Index v5.0.2；下发使用 high 档', 'ready',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'codex', 'GPT-6.1 Terra high', 'codex -m gpt-6.1-terra -c model_reasoning_effort=high', 2, 60, 51,
    54.0, 50.5, 41.4, 'measured', 'Artificial Analysis Codex 榜单 max 档实测，智能指数取 Intelligence Index v5.0.2；下发使用 high 档', 'disabled',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'codex', 'GPT-6 Luna high', 'codex -m gpt-6-luna -c model_reasoning_effort=high', 1, 60, 28,
    38.4, 15.2, 24.1, 'measured', 'Artificial Analysis Codex 榜单 max 档实测，智能指数取 Intelligence Index v5.0.2；下发使用 high 档', 'ready',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'agy', 'Gemini 4 Carbon（high）', 'agy --model gemini-4-carbon-high', 4, 60, 60,
    63.7, 66.2, 40.6, 'measured', 'Artificial Analysis Antigravity CLI 榜单实测（xhigh 档），下发使用 high 档', 'disabled',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'agy', 'Gemini 4 Neon（high）', 'agy --model gemini-4-neon-high', 3, 60, 60,
    64.7, 65.2, 44.4, 'measured', 'Artificial Analysis Antigravity CLI 榜单实测（xhigh 档）；Terminal-Bench 与 FrontierCode 仅有 xhigh 档榜单条目', 'ready',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'agy-wsl', 'Gemini Helium（high）', 'agy-wsl --model gemini-helium-high', 2, 60, 55,
    51.1, 59.6, 39.7, 'measured', 'Artificial Analysis Antigravity CLI 榜单实测（xhigh 档），智能指数取模型页 v5.1 指数；下发使用 high 档', 'ready',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'kimi', 'Kimi K3.1 Pro max', 'kimi -m kimi-code/k3.1-pro', 20, 100, 46,
    56.7, 68.2, 25.5, 'measured', 'Artificial Analysis 实测', 'stopped',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'self', 'DeepSeek V4.1 Flash 1214（high）', 'self --tier flash', 1, 100, 41,
    63.4, 54.0, 29.5, 'measured', 'Artificial Analysis DSH 榜单与模型页 max 档实测；下发使用 high 档', 'ready',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'self', 'GLM-5.4（max）', 'self --tier glm', 4, 25, 41.7,
    60.6, 46.5, 28.2, 'folded', 'SWE-Atlas-QnA-AA 为折算值：该档 AA-Briefcase Elo ÷ Opus 5.5 的 Elo × Opus 5.5 的 SWE-Atlas-QnA-AA，待 AA 公布实测分后替换；其余两项为实测', 'ready',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'self', 'Kimi K3.1 Pro（max）', 'self --tier kimi', 20, 5, 46,
    56.7, 68.2, 25.5, 'measured', 'Artificial Analysis 实测', 'ready',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'self', 'MiniMax M4（high）', 'self --tier minimax', 3, 33, 47,
    59.8, 56.1, 32.9, 'folded', 'SWE-Atlas-QnA-AA 为折算值：该档 AA-Briefcase Elo ÷ Opus 5.5 的 Elo × Opus 5.5 的 SWE-Atlas-QnA-AA，待 AA 公布实测分后替换；其余两项为实测', 'ready',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
),
(
    'self', 'Qwen4-Max（high）', 'self --tier qwen', 10, 10, 43,
    61.8, 47.5, 26.5, 'folded', 'SWE-Atlas-QnA-AA 为折算值：该档 AA-Briefcase Elo ÷ Opus 5.5 的 Elo × Opus 5.5 的 SWE-Atlas-QnA-AA，待 AA 公布实测分后替换；其余两项为实测', 'ready',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
);
