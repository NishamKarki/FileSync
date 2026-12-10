// Author: Rabindra Neupane

// FileSync buttons and navigation share one set of Lucide SVG defaults.
// Callers can override the icon dimensions or accessible label where needed.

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


/*
 * Re-export the Lucide icons used throughout FileSync so other frontend
 * modules can import them from one shared location.
 */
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
    X
};


/*
 * This icon helper was implemented by Rabindra Neupane.
 *
 * Build an inline SVG element from a Lucide icon definition while applying
 * FileSync's shared default size, stroke width, CSS class, and accessibility
 * settings.
 */
export function createLucideIcon(
    activeIconNode: IconNode,
    lucideIconOptions: { size?: number; strokeWidth?: number; className?: string } = {},
): SVGElement {

    // Use FileSync's standard 16px icon size unless the caller overrides it.
    const renderedIconSize = lucideIconOptions.size ?? 16;

    // Use the normal Lucide stroke weight unless a different weight is requested.
    const renderedIconStrokeWidth = lucideIconOptions.strokeWidth ?? 1.75;

    // Always retain the shared lucide-icon class when custom styling is added.
    const renderedIconClassName = lucideIconOptions.className
        ? `lucide-icon ${lucideIconOptions.className}`
        : 'lucide-icon';

    /*
     * The SVG is decorative because the surrounding button or control already
     * provides its accessible label.
     */
    return createElement(activeIconNode, {
        width: renderedIconSize,
        height: renderedIconSize,
        // Pass the separately chosen stroke weight to Lucide.
        'stroke-width': renderedIconStrokeWidth,
        class: renderedIconClassName,
        'aria-hidden': 'true',
    });
}


/*
 * This icon mounting helper was implemented by Rabindra Neupane.
 *
 * Replace the contents of a target element with a generated Lucide icon.
 * The target may be provided directly or located through a CSS selector.
 */
export function mountIcon(
    selectorOrElement: string | Element | null,
    activeIconNode: IconNode,
    mountIconOptions: { size?: number; strokeWidth?: number; className?: string } = {},
): void {

    // Resolve either a CSS selector or an already available DOM element.
    const iconMountElement = typeof selectorOrElement === 'string'
        ? document.querySelector(selectorOrElement)
        : selectorOrElement;

    // Some controls are optional, so silently skip mounting when none exists.
    if (!iconMountElement) return;

    // Replace any previous contents so each icon slot contains only one icon.
    iconMountElement.replaceChildren(
        createLucideIcon(activeIconNode, mountIconOptions),
    );
}