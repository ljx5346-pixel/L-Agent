import './CodeCard.css';
function highlight(line: string) {
  const pattern = /(\/\/.*|#.*|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`|\b(?:const|let|var|function|return|if|else|class|import|export|from|async|await|true|false|null|def|for|while|package|func)\b|\b\d+(?:\.\d+)?\b)/g;
  return line.split(pattern).map((part, index) => {
    const kind = /^(\/\/|#)/.test(part) ? 'comment' : /^["'`]/.test(part) ? 'string' : /^\d/.test(part) ? 'literal' : /^(const|let|var|function|return|if|else|class|import|export|from|async|await|true|false|null|def|for|while|package|func)$/.test(part) ? 'keyword' : '';
    return kind ? <span className={`session-code__${kind}`} key={index}>{part}</span> : part;
  });
}
export interface CodeCardProps { code: string; language?: string; lineNumbers?: boolean }
export function CodeCard({ code, language = 'text', lineNumbers = true }: CodeCardProps) {
  return <div className="session-code"><header><span>⌘ {language}</span><button onClick={() => void navigator.clipboard.writeText(code)}>复制</button></header><pre>{code.split('\n').map((line, index) => <div key={index}>{lineNumbers && <span className="session-code__number">{index + 1}</span>}<code>{language === 'text' ? line || ' ' : highlight(line || ' ')}</code></div>)}</pre></div>;
}
