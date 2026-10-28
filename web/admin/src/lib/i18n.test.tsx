import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { I18nProvider, useI18n } from "./i18n";

function Probe() {
  const { t, locale, dir, setLocale } = useI18n();
  return (
    <div>
      <p data-testid="save">{t("common.save")}</p>
      <p data-testid="state">{locale}/{dir}</p>
      <button type="button" onClick={() => setLocale(locale === "en" ? "ar" : "en")}>switch</button>
    </div>
  );
}

describe("I18nProvider", () => {
  it("switches the whole UI to Arabic, right to left, and remembers it", async () => {
    localStorage.clear();
    render(<I18nProvider><Probe /></I18nProvider>);
    expect(screen.getByTestId("save")).toHaveTextContent("Save");
    expect(screen.getByTestId("state")).toHaveTextContent("en/ltr");

    await userEvent.click(screen.getByRole("button", { name: "switch" }));
    expect(screen.getByTestId("save")).toHaveTextContent("حفظ");
    expect(screen.getByTestId("state")).toHaveTextContent("ar/rtl");
    expect(document.documentElement.dir).toBe("rtl");
    expect(document.documentElement.lang).toBe("ar");
    expect(localStorage.getItem("sooquna.locale")).toBe("ar");
  });
});
