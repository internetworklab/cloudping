"use client";

import { Suspense } from "react";
import { useSearchParams } from "next/navigation";
import { AuthCard, AuthLoading } from "@/components/auth/AuthCard";
import { siteName } from "@/lib/site";
import { AuthorizeFlow } from "./AuthorizeFlow";

function AuthorizeRequest() {
  const searchParams = useSearchParams();
  const requestId = searchParams.get("request_id");
  // A different request id is a different sign-in: remount so no state carries over.
  return <AuthorizeFlow key={requestId ?? ""} requestId={requestId} />;
}

export default function AuthorizePage() {
  // useSearchParams needs a Suspense boundary for the static export; the fallback is what a
  // visitor sees before the page script has loaded.
  return (
    <Suspense
      fallback={
        <AuthCard title={`Sign in to ${siteName}`}>
          <AuthLoading label="Loading the authorization request…" />
        </AuthCard>
      }
    >
      <AuthorizeRequest />
    </Suspense>
  );
}
