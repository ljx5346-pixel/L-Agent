import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import './theme/tokens.css';
import './theme/celadon.css';
import './theme/base.css';
import './components/components.css';
import { App } from './App';

const rootEl = document.getElementById('root');
if (!rootEl) {
  throw new Error('找不到 #root 挂载节点');
}

createRoot(rootEl).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
