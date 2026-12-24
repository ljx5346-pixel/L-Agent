import { createApp } from 'vue';
import './styles.css';
import App from './App.vue';

const appEl = document.getElementById('app');
if (!appEl) {
  throw new Error('找不到 #app 挂载节点');
}

createApp(App).mount(appEl);
