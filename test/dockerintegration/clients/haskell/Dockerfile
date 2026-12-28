# A real OPC XML-DA client, not a generic SOAP stack: opc-xml-da-client
# (olafklinke's, which continues that of mlabs-haskell) hand-writes both
# the request construction and the response parser straight from the
# specification, and its parser is strict — an element the specification
# does not allow at that position is a hard decode error rather than
# something quietly skipped. That strictness is the whole point of testing
# against it.
#
# The dependency layer is expensive — 118 packages, measured at 13 minutes
# cold on 14 cores — but it depends only on stack.yaml, its lock file and
# driver.cabal, so it is built once and reused for every driver change.
#
# The image is that of the resolver's compiler, and by digest, since a tag
# can be built anew. The build fails if stack.yaml.lock does not fit
# stack.yaml, instead of locking something else.
FROM haskell:9.10.2@sha256:d255b225c1682b887d22c1a481a46a621da1bdc3db15f9f1e2be6a03bb2dbc1c AS build

WORKDIR /src
COPY test/dockerintegration/clients/haskell/stack.yaml \
     test/dockerintegration/clients/haskell/stack.yaml.lock \
     test/dockerintegration/clients/haskell/driver.cabal ./
RUN mkdir -p app && printf 'main :: IO ()\nmain = return ()\n' > app/Main.hs
RUN stack build --system-ghc --lock-file error-on-write --only-dependencies

COPY test/dockerintegration/clients/haskell/app/Main.hs app/Main.hs
RUN stack build --system-ghc --lock-file error-on-write --copy-bins --local-bin-path /out

# A second stage purely for size. The build stage carries a GHC
# installation and a compiled Stackage snapshot: 4.7 GB, against a 23 MB
# statically-linked-except-for-libc driver. That matters because CI
# runners are ephemeral and disk-constrained — the image is rebuilt on
# every run there, and 4.7 GB of it plus the layer cache is enough to
# fill an ubuntu-latest runner.
#
# bullseye because haskell:9.10.2 is built on it, so that the glibc is the
# same one. Every library the driver needs is in the image (verified with
# ldd), libgmp for GHC's Integer included, so nothing is installed.
FROM debian:bullseye-slim@sha256:e5b6442dd2e9684cf5e87d8338b5968f3b348636fc0be6d7850a381e3731a2bd

COPY --from=build /out/driver /usr/local/bin/driver

CMD ["driver"]
