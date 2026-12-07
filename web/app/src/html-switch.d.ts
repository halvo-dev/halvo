// The HTML `switch` attribute on `<input type="checkbox">` (MWG `switch`) is
// not in React's DOM types yet. React passes the string value through.
import "react";

declare module "react" {
  interface InputHTMLAttributes<T> {
    switch?: "" | undefined;
  }
}
