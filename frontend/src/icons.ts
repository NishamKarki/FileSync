// Author: Rabindra Neupane
//
// Shared Lucide SVG icon registry and DOM helper builders used across all
// FileSync desktop views.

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

/**
 * Renders a decorative Lucide SVG element with FileSync's default 16px box,
 * 1.75 stroke weight, and shared `lucide-icon` styling class.
 */
export function createLucideIcon(
    iconDefNode: IconNode,
    renderSpecOpts: { size?: number; strokeWidth?: number; className?: string } = {},
): SVGElement {
    const svgBoxSize = renderSpecOpts.size ?? 16;
    const svgStrokeWidth = renderSpecOpts.strokeWidth ?? 1.75;
    const svgCssClass = renderSpecOpts.className
        ? `lucide-icon ${renderSpecOpts.className}`
        : 'lucide-icon';

    // Mark icon decorative since surrounding buttons carry accessible text.
    return createElement(iconDefNode, {
        width: svgBoxSize,
        height: svgBoxSize,
        'stroke-width': svgStrokeWidth,
        class: svgCssClass,
        'aria-hidden': 'true',
    });
}

/**
 * Replaces the child content of targetRef (element or CSS selector) with a
 * freshly created Lucide SVG icon, silently skipping missing optional slots.
 */
export function mountIcon(
    targetRef: string | Element | null,
    iconDefNode: IconNode,
    renderSpecOpts: { size?: number; strokeWidth?: number; className?: string } = {},
): void {
    const resolvedSlotEl = typeof targetRef === 'string'
        ? document.querySelector(targetRef)
        : targetRef;
    if (!resolvedSlotEl) {
        return;
    }

    // Clear prior icon nodes so repeated mounts stay idempotent.
    resolvedSlotEl.replaceChildren(createLucideIcon(iconDefNode, renderSpecOpts));
}
