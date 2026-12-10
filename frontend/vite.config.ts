import { defineConfig } from 'vite';
import tailwindcss from '@tailwindcss/vite';

// Compile Tailwind with the application styles in the Vite bundle.
// Wails serves that bundle from the desktop application.
export default defineConfig({
    plugins: [tailwindcss()],
});
