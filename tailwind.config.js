/** eUprava (eds-angular) design tokens — all colors resolve to CSS variables so the
 *  light/dark switch works without any dark: variants in templates. */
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
        secondary: v("secondary"), "on-secondary": v("on-secondary"),
        "secondary-container": v("secondary-container"), "on-secondary-container": v("on-secondary-container"),
        tertiary: v("tertiary"), "on-tertiary": v("on-tertiary"),
        "tertiary-container": v("tertiary-container"), "on-tertiary-container": v("on-tertiary-container"),
        error: v("error"), "on-error": v("on-error"),
        "error-container": v("error-container"), "on-error-container": v("on-error-container"),
        success: v("success"), warning: v("warning"), info: v("info"), "on-info": v("on-info"),
        outline: v("outline"), "outline-variant": v("outline-variant"),
        "inverse-surface": v("inverse-surface"), "inverse-on-surface": v("inverse-on-surface"),
        "brand-navy": "#003964", "brand-red": "#E31E30",
      },
      fontFamily: {
        // Orto RNIDS is licensed/custom and unavailable offline — spec-mandated fallback stack.
        sans: ["system-ui", "Roboto", "Arial", "sans-serif"],
      },
      screens: { sm: "600px", md: "905px", lg: "1240px", xl: "1440px" },
      borderRadius: { eds: "8px", field: "6px" },
      boxShadow: {
        "eds-1": "0 1px 3px rgba(0,0,0,.12), 0 1px 2px rgba(0,0,0,.14)",
        "eds-2": "0 2px 6px rgba(0,0,0,.14), 0 1px 2px rgba(0,0,0,.12)",
        "eds-hover": "0 4px 8px 3px rgba(0,0,0,.15)",
      },
      maxWidth: { container: "1200px" },
    },
  },
};
