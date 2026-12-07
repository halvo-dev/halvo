import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { TotpEnrollment } from "@/features/auth/factor-ui";
import { renderWithProviders } from "@/test/render";

const SECRET = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";

describe("TotpEnrollment (D2)", () => {
  it("links an otpauth URI", () => {
    renderWithProviders(
      <TotpEnrollment
        setup={{
          secret: SECRET,
          otpauth_uri: `otpauth://totp/Halvo:admin?secret=${SECRET}`,
          qr_png: "",
        }}
        onConfirm={async () => {}}
      />,
    );
    expect(
      screen.getByRole("link", { name: "Open in an authenticator app on this device" }),
    ).toHaveAttribute("href", `otpauth://totp/Halvo:admin?secret=${SECRET}`);
  });

  it("never turns another scheme into a link (defence in depth)", () => {
    renderWithProviders(
      <TotpEnrollment
        setup={{ secret: SECRET, otpauth_uri: "javascript:alert(1)", qr_png: "" }}
        onConfirm={async () => {}}
      />,
    );
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
    expect(screen.getByText("ABCD EFGH IJKL MNOP QRST UVWX YZ23 4567")).toBeInTheDocument();
  });
});
