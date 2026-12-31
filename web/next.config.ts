import type { NextConfig } from "next";

const nextConfig: NextConfig = {
  output: "export",
  // Static exports have no rewrites. Development proxies the complete /api
  // prefix to the Hub without stripping it, including NDJSON streams.
  ...(process.env.NODE_ENV === "development" ? {
    rewrites() {
      return [{
        source: "/api/:path*",
        destination: `${process.env.HUB_ORIGIN ?? "http://hub-dev:8084"}/api/:path*`,
      }];
    },
  } : {}),
};

export default nextConfig;
