import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import './consoleBridge.js'
import './index.css'
import App from './App.jsx'

createRoot(document.getElementById('root')).render(
  <StrictMode>
    <App />
  </StrictMode>,
)
