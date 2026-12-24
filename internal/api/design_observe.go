package api

var (
	DesignInspect    = Method[DesignObserveParams, DesignInspectResult]{"design.inspect"}
	DesignScreenshot = Method[DesignObserveParams, DesignScreenshotResult]{"design.screenshot"}
	DesignInteract   = Method[DesignInteractParams, DesignObservation]{"design.interact"}
)

// DesignObserveParams 沿用预览的工作区和修订规则。首次调用省略 observationId，后续携带它复用同一标签。
// 复用时 id、工作区和 revision 必须一致，page 和 viewport 省略时沿用首次定位。
type DesignObserveParams struct {
	WorkspacePath string `json:"workspacePath"`
	ID            string `json:"id"`
	// 0 表示当前稿，正值指定只读快照。
	Revision      int            `json:"revision,omitempty"`
	Page          string         `json:"page,omitempty"`
	Viewport      DesignViewport `json:"viewport,omitempty"`
	ObservationID string         `json:"observationId,omitempty"`
	Offline       bool           `json:"offline,omitempty"`
}

// DesignViewport 使用 CSS 像素，默认 1280×820。
type DesignViewport struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

type DesignInteractParams struct {
	DesignObserveParams
	// click、input 使用 CSS 选择器，scroll 省略选择器时滚动整个页面。
	Action   string `json:"action"`
	Selector string `json:"selector,omitempty"`
	// input 替换输入框内容。
	Text string `json:"text,omitempty"`
	// 相对滚动量，单位为 CSS 像素。
	DeltaX int `json:"deltaX,omitempty"`
	DeltaY int `json:"deltaY,omitempty"`
}

// DesignObservation 描述独立观察页。当前稿的修订号与源码代次共同标识本次渲染。
type DesignObservation struct {
	ObservationID string `json:"observationId"`
	ID            string `json:"id"`
	Revision      int    `json:"revision"`
	Historical    bool   `json:"historical"`
	ServingMode   string `json:"servingMode"`
	// 实时页取源码代次，静态页取实际产物代次。
	RenderedGeneration int64 `json:"renderedGeneration"`
	// Page 是初始定位，URL 随页内路由变化。
	Page      string         `json:"page"`
	URL       string         `json:"url"`
	Viewport  DesignViewport `json:"viewport"`
	StateNote string         `json:"stateNote"`
}

type DesignScreenshotResult struct {
	DesignObservation
	MediaType  string `json:"mediaType"`
	DataBase64 string `json:"dataBase64"`
}

type DesignInspectResult struct {
	DesignObservation
	Title     string           `json:"title"`
	Text      string           `json:"text"`
	Elements  []DesignElement  `json:"elements"`
	Overflow  []DesignOverflow `json:"overflow"`
	Console   []string         `json:"console"`
	Truncated bool             `json:"truncated"`
}

// DesignElement 坐标相对当前视口左上角，单位为 CSS 像素。
type DesignElement struct {
	Selector string `json:"selector"`
	Tag      string `json:"tag"`
	Role     string `json:"role,omitempty"`
	Text     string `json:"text,omitempty"`
	X        int    `json:"x"`
	Y        int    `json:"y"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
}

type DesignOverflow struct {
	DesignElement
	// 超过容器可视区域的尺寸，单位为 CSS 像素。
	ExcessX int `json:"excessX"`
	ExcessY int `json:"excessY"`
}
