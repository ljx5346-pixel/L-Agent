package api

var (
	// 保持 design.info 的协议名和基础字段，旧客户端可继续按 DesignDetail 解码。
	DesignHistoryInfo  = Method[DesignInfoParams, DesignHistoryDetail]{DesignInfo.Name}
	DesignSnapshot     = Method[DesignSnapshotParams, DesignDetail]{"design.snapshot"}
	DesignRestore      = Method[DesignRestoreParams, DesignDetail]{"design.restore"}
	DesignFork         = Method[DesignForkParams, DesignDetail]{"design.fork"}
	DesignConfirm      = Method[DesignConfirmParams, DesignConfirmedInfo]{"design.confirm"}
	DesignConfirmedGet = Method[DesignInfoParams, DesignConfirmedDetail]{"design.confirmed"}
	DesignUnconfirm    = Method[DesignInfoParams, DesignUnconfirmResult]{"design.unconfirm"}
)

type DesignSnapshotParams struct {
	WorkspacePath string `json:"workspacePath"`
	ID            string `json:"id"`
	// ExpectedRevision 是调用者最后看到的在手稿修订。
	ExpectedRevision int `json:"expectedRevision"`
}

type DesignRestoreParams struct {
	DesignSnapshotParams
	// Revision 指定已封存的来源版本，可早于 ExpectedRevision。
	Revision int `json:"revision"`
}

type DesignForkParams struct {
	DesignRestoreParams
	Name string `json:"name,omitempty"`
}

// DesignConfirmParams 是 design.confirm 的参数：把稿件已封存的修订记录为用户确认的不可变定稿。
// Revision 为 0 时先封存在手改动再确认当前修订；大于 0 时只确认所选已封存修订。
type DesignConfirmParams struct {
	DesignSnapshotParams
	Revision int `json:"revision,omitempty"`
}

// DesignUnconfirmResult 是 design.unconfirm 的返回；方案原本未确认时 WasConfirmed 为 false，仍视为成功。
type DesignUnconfirmResult struct {
	SchemeID     string `json:"schemeId"`
	WasConfirmed bool   `json:"wasConfirmed"`
}

// DesignConfirmedInfo 描述某方案（稿件）当前被用户确认的不可变修订。
type DesignConfirmedInfo struct {
	// SchemeID 是方案（稿件）稳定 ID，同一工作区内按方案分别记录确认。
	SchemeID string `json:"schemeId"`
	Name     string `json:"name"`
	// Revision 是已封存并获确认的修订号，仅能按此修订读取定稿快照。
	Revision int    `json:"revision"`
	Digest   string `json:"digest"`
	// ConfirmedAt 是用户确认时间，Unix 毫秒。
	ConfirmedAt int64 `json:"confirmedAt"`
}

// DesignConfirmedDetail 是 design.confirmed 的返回：确认记录与对应已封存快照的只读元数据。
type DesignConfirmedDetail struct {
	DesignConfirmedInfo
	WorkspacePath string   `json:"workspacePath"`
	Entry         string   `json:"entry"`
	Pages         []string `json:"pages"`
	HasArtifact   bool     `json:"hasArtifact"`
}

type DesignHistoryDetail struct {
	DesignDetail
	Versions []DesignVersion `json:"versions"`
	// Schemes 包括当前稿和同工作区内具备分叉关系的方案。
	Schemes []DesignScheme `json:"schemes"`
	// Confirmed 是当前稿最近一次由用户确认的不可变修订；尚未确认时省略。
	Confirmed *DesignConfirmedInfo `json:"confirmed,omitempty"`
}

type DesignVersion struct {
	Revision int    `json:"revision"`
	Digest   string `json:"digest"`
	// SavedAt 为 Unix 毫秒。
	SavedAt     int64        `json:"savedAt"`
	Entry       string       `json:"entry"`
	Pages       []string     `json:"pages"`
	Source      DesignSource `json:"source"`
	HasArtifact bool         `json:"hasArtifact"`
}

type DesignScheme struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int    `json:"revision"`
	// Origin 仅记录分叉时的来源，原稿无此字段。
	Origin *DesignSource `json:"origin,omitempty"`
	// Confirmed 是该方案最近一次由用户确认的不可变修订；尚未确认时省略。
	Confirmed *DesignConfirmedInfo `json:"confirmed,omitempty"`
}
