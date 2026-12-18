/** face_search design tokens — CSS-variable driven (light/dark). */
const v = (name) => `rgb(var(--c-${name}) / <alpha-value>)`;

module.exports = {
  content: ["./web/templates/**/*.html", "./web/static/app.js"],
  darkMode: "class",
  theme: {
    extend: {
      colors: {
        surface: v("surface"), "on-surface": v("on-surface"),
        "surface-lowest": v("surface-lowest"), "surface-low": v("surface-low"),
        "surface-container": v("surface-container"), "surface-high": v("surface-high"),
        "surface-highest": v("surface-highest"),
        "surface-variant": v("surface-variant"), "on-surface-variant": v("on-surface-variant"),
        primary: v("primary"), "on-primary": v("on-primary"),
        "primary-container": v("primary-container"), "on-primary-container": v("on-primary-container"),
        accent: v("accent"), "on-accent": v("on-accent"),
        secondary: v("secondary"), "on-secondary": v("on-secondary"),
        "secondary-container": v("secondary-container"), "on-secondary-container": v("on-secondary-container"),
        tertiary: v("tertiary"), "on-tertiary": v("on-tertiary"),
        "tertiary-container": v("tertiary-container"), "on-tertiary-container": v("on-tertiary-container"),
        error: v("error"), "on-error": v("on-error"),
        "error-container": v("error-container"), "on-error-container": v("on-error-container"),
        success: v("success"), warning: v("warning"), info: v("info"), "on-info": v("on-info"),
        outline: v("outline"), "outline-variant": v("outline-variant"),
        "inverse-surface": v("inverse-surface"), "inverse-on-surface": v("inverse-on-surface"),
        "brand-navy": "#44403b", "brand-red": "#0a59d2",
      },
      fontFamily: {
        sans: ["Inter", "system-ui", "-apple-system", "Segoe UI", "Roboto", "Arial", "sans-serif"],
        display: ["Waldenburg", "Inter", "system-ui", "-apple-system", "Segoe UI", "Roboto", "Arial", "sans-serif"],
        mono: ["ui-monospace", "SFMono-Regular", "Menlo", "Monaco", "Consolas", "Liberation Mono", "Courier New", "monospace"],
      },
      screens: { sm: "600px", md: "905px", lg: "1240px", xl: "1440px" },
      borderRadius: { sm: "4px", md: "10px", lg: "12px", xl: "16px", eds: "12px", field: "10px" },
      boxShadow: {
        "eds-1": "rgba(0,0,0,0) 0px 0px 0px 0px, rgba(0,0,0,0) 0px 0px 0px 0px, rgba(0,0,0,0.06) 0px 0px 1px 0px, rgba(0,0,0,0.04) 0px 1px 2px 0px, rgba(0,0,0,0.04) 0px 2px 6px 0px",
        "eds-2": "rgba(0,0,0,0) 0px 0px 0px 0px, rgba(0,0,0,0) 0px 0px 0px 0px, rgba(0,0,0,0.08) 0px 0px 1px 0px, rgba(0,0,0,0.06) 0px 2px 4px 0px, rgba(0,0,0,0.06) 0px 8px 16px 0px",
        "eds-hover": "rgba(0,0,0,0) 0px 0px 0px 0px, rgba(0,0,0,0) 0px 0px 0px 0px, rgba(0,0,0,0.10) 0px 0px 1px 0px, rgba(0,0,0,0.06) 0px 4px 8px 0px, rgba(0,0,0,0.06) 0px 12px 24px 0px",
        "card": "rgb(255,255,255) 0px 0px 0px 0px inset, rgba(0,0,0,0.075) 0px 0px 0px 0.5px inset, rgba(0,0,0,0) 0px 0px 0px 0px",
      },
      maxWidth: { container: "1200px" },
      transitionDuration: { DEFAULT: "300ms", fast: "150ms", slow: "500ms" },
      transitionTimingFunction: { DEFAULT: "cubic-bezier(0.4, 0, 0.2, 1)" },
    },
  },
};
