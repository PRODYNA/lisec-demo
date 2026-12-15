FROM mcr.microsoft.com/dotnet/sdk:11.0 AS build
WORKDIR /src
COPY . ./
RUN dotnet restore
ARG VERSION=undefined
# MSBuild would read the VERSION build arg as $(Version), which must be SemVer.
RUN env -u VERSION dotnet publish -c Release -p:InformationalVersion=${VERSION} -o /app --no-restore

FROM mcr.microsoft.com/dotnet/aspnet:11.0
WORKDIR /app
COPY --from=build /app ./
# Unprivileged user (the distroless "nonroot" UID).
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["dotnet", "CalculatorFrontend.dll"]
CMD ["service"]
