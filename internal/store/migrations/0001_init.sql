CREATE TABLE workspaces (
    path           TEXT    NOT NULL PRIMARY KEY COLLATE NOCASE,
    favorite       INTEGER NOT NULL DEFAULT 0 CHECK (favorite IN (0, 1)),
    last_opened_at INTEGER NOT NULL,
    open_count     INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE layouts (
    workspace_path TEXT    NOT NULL PRIMARY KEY COLLATE NOCASE,
    data           TEXT    NOT NULL,
    updated_at     INTEGER NOT NULL
);
