/*
 * 命令行格式化工具
 * 把命令与参数拼成可直接写入 Shell 标准输入的单行命令行，供「在终端中运行工具」与
 * 外部主Agent 启动路径共用。转义口径与 internal/daemon/terminal.go 的 joinToolCommandLine
 * 保持一致：含空白或双引号的参数用双引号包裹，内部引号与紧邻结束引号的反斜杠需转义。
 */

/** 判断参数是否需要包裹双引号：空串、含空白或含双引号时都要包。 */
function needsQuote(arg: string): boolean {
  return arg === '' || /[ \t"]/.test(arg);
}

/** 按 Windows 命令行惯例给单个参数加引号。 */
function quoteArg(arg: string): string {
  if (!needsQuote(arg)) {
    return arg;
  }
  let out = '"';
  for (let i = 0; i < arg.length; i += 1) {
    const ch = arg[i];
    if (ch === '\\') {
      // 连续反斜杠只在紧跟结束引号时才需加倍，其余位置原样保留。
      let count = 1;
      while (arg[i + count] === '\\') {
        count += 1;
      }
      i += count - 1;
      const next = arg[i + 1];
      out += '\\'.repeat(next === undefined || next === '"' ? count * 2 : count);
      continue;
    }
    if (ch === '"') {
      out += '\\"';
      continue;
    }
    out += ch;
  }
  return `${out}"`;
}

/** 把命令与参数拼成单行命令行，用于写入 Shell 载体执行。 */
export function formatCommand(command: string, args: string[]): string {
  return [command.trim(), ...args].map(quoteArg).join(' ');
}
