// Next 16's replacement for middleware. It does two things, both decided by
// whether a session cookie exists:
//   - "/", the default page, goes straight to the dashboard with a cookie and
//     straight to sign-in without one.
//   - The pages behind sign-in send a visitor without a cookie to sign-in.
// It checks that the cookie exists, not that it is valid: the server layout
// verifies it with GET /api/auth/me. A visitor whose cookie has expired
// therefore goes "/" -> "/overview" -> "/sign-in", which is one extra hop and
// never a loop, because nothing redirects back to "/".
//
// It must not run on /sign-in or /sign-up. A browser can hold an expired
// cookie, and redirecting away from those pages would loop; they decide for
// themselves with getMe().

import { NextResponse, type NextRequest } from "next/server";

const SESSION_COOKIES = ["__Host-sage_session", "sage_session"];

const DASHBOARD = "/overview";
const SIGN_IN = "/sign-in";

// A cookie with an empty value, such as one the backend just cleared, is not a session.
function hasSessionCookie(request: NextRequest): boolean {
  return SESSION_COOKIES.some((name) => request.cookies.get(name)?.value);
}

export function proxy(request: NextRequest) {
  const { pathname, search } = request.nextUrl;

  // The matcher already excludes these; this keeps the no-loop rule true even
  // if someone widens the matcher later.
  if (pathname === "/sign-in" || pathname === "/sign-up") return NextResponse.next();

  // The default page has no content of its own, so there is no "next" to
  // remember and the query string is dropped.
  if (pathname === "/") {
    const target = request.nextUrl.clone();
    target.pathname = hasSessionCookie(request) ? DASHBOARD : SIGN_IN;
    target.search = "";
    return NextResponse.redirect(target);
  }

  if (hasSessionCookie(request)) return NextResponse.next();

  const signIn = request.nextUrl.clone();
  signIn.pathname = SIGN_IN;
  signIn.search = "";
  signIn.searchParams.set("next", pathname + search);
  return NextResponse.redirect(signIn);
}

export const config = {
  matcher: [
    "/",
    "/overview",
    "/incidents/:path*",
    "/topology/:path*",
    "/chat/:path*",
    "/clusters/:path*",
    "/settings/:path*",
  ],
};
