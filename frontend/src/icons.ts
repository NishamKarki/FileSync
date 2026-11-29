// Author: Rabindra Neupane
// Shared Lucide icon helpers so all buttons and nav items use consistent stroke icons.
import {
    Activity,
    AlertTriangle,
    Archive,
    ArrowLeft,
    ArrowLeftRight,
    Check,
    CheckCircle2,
    ChevronDown,
    ChevronRight,
    Clock,
    Copy,
    Download,
    File,
    Folder,
    FolderPlus,
    FolderSync,
    Laptop,
    Lock,
    MoreHorizontal,
    Network,
    Plus,
    RefreshCw,
    ScrollText,
    Search,
    Send,
    Settings,
    ShieldCheck,
    SlidersHorizontal,
    Terminal,
    Trash2,
    X,
    createElement,
    type IconNode,
} from 'lucide';

export {
    Activity,
    AlertTriangle,
    Archive,
    ArrowLeft,
    ArrowLeftRight,
    Check,
    CheckCircle2,
    ChevronDown,
    ChevronRight,
    Clock,
    Copy,
    Download,
    File,
    Folder,
    FolderPlus,
    FolderSync,
    Laptop,
    Lock,
    MoreHorizontal,
    Network,
    Plus,
    RefreshCw,
    ScrollText,
    Search,
    Send,
    Settings,
    ShieldCheck,
    SlidersHorizontal,
    Terminal,
    Trash2,
    X,
};

// Rabindra Neupane
// Builds an inline SVG icon element from a Lucide icon definition.
export function createLucideIcon(
    iconNode: IconNode,
    options: { size?: number; strokeWidth?: number; className?: string } = {},
): SVGElement {
    const iconSize = options.size ?? 16;
    const strokeWidth = options.strokeWidth ?? 1.75;
    const className = options.className ? `lucide-icon ${options.className}` : 'lucide-icon';
    return createElement(iconNode, {
        width: iconSize,
        height: iconSize,
        'stroke-width': strokeWidth,
        class: className,
        'aria-hidden': 'true',
    });
}

// Rabindra Neupane
// Replaces the contents of a target element with a mounted Lucide icon.
export function mountIcon(
    selectorOrElement: string | Element | null,
    iconNode: IconNode,
    options: { size?: number; strokeWidth?: number; className?: string } = {},
): void {
    const targetElement = typeof selectorOrElement === 'string'
        ? document.querySelector(selectorOrElement)
        : selectorOrElement;
    if (!targetElement) return;
    targetElement.replaceChildren(createLucideIcon(iconNode, options));
}
