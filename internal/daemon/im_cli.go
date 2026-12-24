// myagent im send 命令行入口：通过 daemon 的主动发送能力向微信联系人发送消息。
// 参数、标准输入、格式与退出码遵循 Document/架构设计/MyAgent架构设计.md 第九章及 send.py 约定。
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

const (
	imExitOK          = 0
	imExitBadArgs     = 2
	imExitNotFound    = 3
	imExitAmbiguous   = 4
	imExitSendFailed  = 5
	imExitUnavailable = 6

	imCLIDialTimeout = 3 * time.Second
	imCLISendTimeout = 30 * time.Second
)

const imCLIUsage = `用法：
  myagent im send <姓名或别名> <文字> [--format plain|markdown]
  myagent im send <姓名或别名> --stdin [--format plain|markdown]

退出码：0 成功；2 参数或通讯录错误；3 联系人未找到；4 匹配到多人；5 发送失败；6 服务未运行。`

// RunIMCLI 处理 im 子命令，目前仅开放 myagent im send 入口。
func RunIMCLI(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, imCLIUsage)
		return imExitBadArgs
	}
	if args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(os.Stdout, imCLIUsage)
		return imExitOK
	}
	if args[0] != "send" {
		fmt.Fprintf(os.Stderr, "未知子命令：%s\n%s\n", args[0], imCLIUsage)
		return imExitBadArgs
	}
	return runIMSendCLI(args[1:])
}

type imSendCLIOptions struct {
	query    string
	text     string
	useStdin bool
	format   string
}

// parseIMSendArgs 支持选项出现在位置参数前或后（与 Python argparse 行为一致）。
func parseIMSendArgs(args []string) (imSendCLIOptions, bool, error) {
	opts := imSendCLIOptions{format: api.WeixinFormatPlain}
	var positional []string
	stopFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !stopFlags {
			switch {
			case arg == "--":
				stopFlags = true
				continue
			case arg == "-h" || arg == "--help":
				return opts, true, nil
			case arg == "--stdin":
				opts.useStdin = true
				continue
			case arg == "--format":
				if i+1 >= len(args) {
					return opts, false, errors.New("--format 缺少取值（plain 或 markdown）")
				}
				i++
				opts.format = strings.ToLower(strings.TrimSpace(args[i]))
				continue
			case strings.HasPrefix(arg, "--format="):
				opts.format = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(arg, "--format=")))
				continue
			case strings.HasPrefix(arg, "-"):
				return opts, false, fmt.Errorf("未知参数：%s", arg)
			}
		}
		positional = append(positional, arg)
	}

	if len(positional) == 0 {
		return opts, false, errors.New("缺少联系人姓名或别名")
	}
	opts.query = strings.TrimSpace(positional[0])
	if opts.query == "" {
		return opts, false, errors.New("联系人姓名或别名不能为空")
	}
	if opts.format != api.WeixinFormatPlain && opts.format != api.WeixinFormatMarkdown {
		return opts, false, fmt.Errorf("--format 只接受 plain 或 markdown，实际为 %q", opts.format)
	}
	if opts.useStdin {
		if len(positional) > 1 {
			return opts, false, errors.New("使用 --stdin 时不能再传入位置参数正文")
		}
	} else {
		if len(positional) < 2 {
			return opts, false, errors.New("缺少消息正文（可直接传入或使用 --stdin）")
		}
		if len(positional) > 2 {
			return opts, false, errors.New("参数过多，请用引号包裹正文或使用 --stdin")
		}
		opts.text = positional[1]
	}
	return opts, false, nil
}

func runIMSendCLI(args []string) int {
	opts, help, err := parseIMSendArgs(args)
	if help {
		fmt.Fprintln(os.Stdout, imCLIUsage)
		return imExitOK
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n%s\n", err, imCLIUsage)
		return imExitBadArgs
	}

	text := opts.text
	if opts.useStdin {
		data, readErr := io.ReadAll(os.Stdin)
		if readErr != nil {
			fmt.Fprintf(os.Stderr, "读取标准输入失败：%v\n", readErr)
			return imExitBadArgs
		}
		text = string(data)
	}
	if strings.TrimSpace(text) == "" {
		fmt.Fprintln(os.Stderr, "消息内容为空")
		return imExitBadArgs
	}

	dialCtx, dialCancel := context.WithTimeout(context.Background(), imCLIDialTimeout)
	client, err := rpc.Dial(dialCtx, "", api.ClientCLI, 0)
	dialCancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "连接 myagent daemon 失败（服务可能未运行，请先执行 myagent daemon start）：%v\n", err)
		return imExitUnavailable
	}
	defer func() { _ = client.Close() }()

	callCtx, callCancel := context.WithTimeout(context.Background(), imCLISendTimeout)
	defer callCancel()

	res, err := rpc.Call(callCtx, client, api.WeixinSend, api.WeixinSendParams{
		Query:  opts.query,
		Text:   text,
		Format: opts.format,
	})
	if err != nil {
		return reportIMSendError(err)
	}
	if !res.Sent {
		fmt.Fprintln(os.Stderr, "发送失败：未收到服务端确认")
		return imExitSendFailed
	}
	fmt.Printf("已发送给：%s\n", res.Name)
	return imExitOK
}

func reportIMSendError(err error) int {
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case api.ErrInvalidParams:
			fmt.Fprintf(os.Stderr, "%s\n", rpcErr.Message)
			return imExitBadArgs
		case api.ErrWeixinTargetNotFound:
			fmt.Fprintf(os.Stderr, "%s\n", rpcErr.Message)
			return imExitNotFound
		case api.ErrWeixinTargetAmbiguous:
			fmt.Fprintf(os.Stderr, "%s\n", rpcErr.Message)
			return imExitAmbiguous
		case api.ErrWeixinNotConnected, api.ErrWeixinBotNotFound, api.ErrWeixinDeliveryFailed:
			fmt.Fprintf(os.Stderr, "发送失败：%s\n", rpcErr.Message)
			return imExitSendFailed
		default:
			fmt.Fprintf(os.Stderr, "发送失败：%s\n", rpcErr.Message)
			return imExitSendFailed
		}
	}
	fmt.Fprintf(os.Stderr, "发送失败：%v\n", err)
	return imExitSendFailed
}
