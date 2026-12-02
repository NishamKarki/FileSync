import { defineConfig } from 'vite';
import tailwindcss from '@tailwindcss/vite';

// Load Tailwind through Vite so the build includes the workspace styles.
export default defineConfig({
    plugins: [tailwindcss()],
});
