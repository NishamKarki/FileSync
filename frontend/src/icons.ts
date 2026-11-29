import {
    Activity,
    AlertTriangle,
    ArrowLeftRight,
    CheckCircle2,
    ChevronDown,
    Download,
    File,
    FolderSync,
    Network,
    Plus,
    RefreshCw,
    Search,
    Send,
    SlidersHorizontal,
    Trash2,
    X,
    createElement,
    type IconNode,
} from 'lucide';

export {
    Activity,
    AlertTriangle,
    ArrowLeftRight,
    CheckCircle2,
    ChevronDown,
    Download,
    File,
    FolderSync,
    Network,
    Plus,
    RefreshCw,
    Search,
    Send,
    SlidersHorizontal,
    Trash2,
    X,
};

export function createLucideIcon(
    iconNode: IconNode,
    options: { size?: number; strokeWidth?: number; className?: string } = {},
): SVGElement {
    const size = options.size ?? 16;
    const strokeWidth = options.strokeWidth ?? 1.75;
    const className = options.className ? `lucide-icon ${options.className}` : 'lucide-icon';
    return createElement(iconNode, {
        width: size,
        height: size,
        'stroke-width': strokeWidth,
        class: className,
        'aria-hidden': 'true',
    });
}

export function mountIcon(
    selectorOrElement: string | Element | null,
    iconNode: IconNode,
    options: { size?: number; strokeWidth?: number; className?: string } = {},
): void {
    const target = typeof selectorOrElement === 'string'
        ? document.querySelector(selectorOrElement)
        : selectorOrElement;
    if (!target) return;
    target.replaceChildren(createLucideIcon(iconNode, options));
}
