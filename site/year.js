// The footer year moves forward on its own and never backwards.
export function footerYear(built, now = new Date()) {
  return Math.max(Number(built) || 0, now.getFullYear());
}
if (typeof document !== "undefined") {
  const el = document.getElementById("year");
  if (el) el.textContent = String(footerYear(el.textContent));
}
