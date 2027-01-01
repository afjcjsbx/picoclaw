// Compatibility shim for packages that still require("html-minifier-terser").
// html-minifier-terser has no patched release; use the maintained html-minifier
// package (>=5.6.4) instead. html-minifier is ESM-only, so wrap its dynamic
// import for CommonJS callers such as Docusaurus and html-webpack-plugin.
module.exports = {
  async minify(input, options) {
    const { minify } = await import('html-minifier');
    return minify(input, options);
  },
};
