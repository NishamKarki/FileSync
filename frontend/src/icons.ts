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
    // Apply consistent defaults when the caller does not request a size or stroke.
    const iconSize = options.size ?? 16;
    // Use the standard stroke unless the caller asks for a different weight.
    const strokeWidth = options.strokeWidth ?? 1.75;
    // Keep the shared icon class when the caller supplies additional styling.
    const className = options.className ? `lucide-icon ${options.className}` : 'lucide-icon';
    // Hide the decorative SVG from assistive technology.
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
    // Resolve either a selector or an existing element to its mount point.
    const targetElement = typeof selectorOrElement === 'string'
        ? document.querySelector(selectorOrElement)
        : selectorOrElement;
    // Skip icons for controls that are absent in the current view.
    if (!targetElement) return;
    targetElement.replaceChildren(createLucideIcon(iconNode, options));
}
