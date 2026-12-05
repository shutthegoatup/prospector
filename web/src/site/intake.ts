// intakeFrom is where the front page's form sends enquiries, read from what the server put
// on the page, or "" for no form: the server named nowhere, or the page was reached at an
// origin other than the one the intake route answers, where the form would be refused.
export function intakeFrom(page: string | undefined, origin: string): string {
  try {
    const got = JSON.parse(page ?? "null");
    return got && typeof got.intake === "string" && got.origin === origin ? got.intake : "";
  } catch {
    return "";
  }
}
