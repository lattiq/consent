// The only place the console writes markup into the page. Callers pass strings built by views.js,
// where every dynamic value went through esc(). Keeping one sink lets ESLint (no-unsanitized) flag
// any other innerHTML or insertAdjacentHTML use.

/**
 * @param {Element} node
 * @param {string} html
 */
export function setHtml(node, html) {
  // eslint-disable-next-line no-unsanitized/property -- html is built with esc()
  node.innerHTML = html;
}

/**
 * @param {Element} node
 * @param {InsertPosition} position
 * @param {string} html
 */
export function insertHtml(node, position, html) {
  // eslint-disable-next-line no-unsanitized/method -- html is built with esc()
  node.insertAdjacentHTML(position, html);
}

/**
 * @param {string} id
 * @returns {HTMLInputElement}
 */
export const inputById = id =>
  /** @type {HTMLInputElement} */ (document.getElementById(id));

/**
 * @param {Event} event
 * @returns {HTMLElement}
 */
export const targetOf = event => /** @type {HTMLElement} */ (event.target);

/**
 * @param {Event} event
 * @returns {FormData}
 */
export const formOf = event =>
  new FormData(/** @type {HTMLFormElement} */ (event.target));

/**
 * @param {Event} event
 * @param {string} selector
 * @returns {HTMLElement | null}
 */
export const closestOf = (event, selector) =>
  /** @type {HTMLElement | null} */ (
    targetOf(event).closest?.(selector) ?? null
  );
